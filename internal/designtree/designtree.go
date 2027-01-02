// Package designtree works out the git tree id of each cuttle unit of a design folder, for the
// gap report's applied-tree check (docs/GAP-REPORT.md 3a). A unit has an id only when its files are,
// byte for byte and mode for mode, those of the commit: the id of the files, worked out here, is then
// the one of the committed tree, which is what cuttle sees when it ingests the commit. The gap package
// is pure and cannot run git; the CLIs call this and hand the answer to gap.Run.
//
// The design may be a stranger's, and a repository's own settings can name programs for git to run. So git
// is asked one thing only, the id of a committed tree, and reads none of the unit's files.
package designtree

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"path"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/manifest"
	"github.com/joyautomation/reef/internal/plainfs"
)

var treeID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Units returns the tree id of each unit's folder in designDir, which is where the format has it. A unit that has none (no git, no
// repository, not committed, or files other than the commit's) gets a Problem and no id: the applied check can
// then never pass. The words of a Problem are this package's own, so that they are the same on every machine.
func Units(designDir string, format manifest.Format, units []string) map[string]gap.UnitTree {
	design, err := plainfs.Open(designDir)
	if err != nil {
		out := map[string]gap.UnitTree{}
		for _, u := range units {
			out[u] = gap.UnitTree{Problem: "the design folder cannot be read"}
		}
		return out
	}
	defer design.Close()
	return in(designDir, design, format, units)
}

func in(designDir string, design fs.FS, format manifest.Format, units []string) map[string]gap.UnitTree {
	ctx, cancel := context.WithTimeout(context.Background(), gitTime)
	defer cancel()
	out := map[string]gap.UnitTree{}
	for _, u := range units {
		out[u] = one(ctx, designDir, design, format, u)
	}
	return out
}

func one(ctx context.Context, designDir string, design fs.FS, format manifest.Format, unit string) gap.UnitTree {
	if !manifest.ValidCuttleName(unit) {
		return gap.UnitTree{Problem: "not a unit name"}
	}
	dir := format.UnitDir(unit)
	here, err := treeOf(design, dir)
	if err != nil {
		return gap.UnitTree{Problem: "./" + dir + " cannot be read as git's files: " + err.Error()}
	}
	committed, err := committedTree(ctx, designDir, "./"+dir)
	if err != nil {
		return gap.UnitTree{Problem: "git gives no committed tree of ./" + dir + " (" + err.Error() + ")"}
	}
	if here != committed {
		return gap.UnitTree{Problem: "./" + dir + " has files that are not committed as they are here (changed, new, also where git ignores " +
			"them, or with other modes or line ends)"}
	}
	return gap.UnitTree{ID: committed}
}

// treeOf is the id that git would give the folder dir if every file in it was committed as it is. What git
// can't hold as a file, or would hold as something else, is an error: a link, a pipe, a .git.
func treeOf(fsys fs.FS, dir string) (string, error) {
	id, _, err := tree(fsys, dir)
	return hex.EncodeToString(id[:]), err
}

// tree is treeOf, and says whether there is a file in it: git has no empty folders.
func tree(fsys fs.FS, dir string) (id [sha1.Size]byte, any bool, err error) {
	entries, err := fs.ReadDir(fsys, dir)
	if err != nil {
		return id, false, err
	}
	type row struct{ sortedAs, text string }
	var rows []row
	for _, e := range entries {
		p := path.Join(dir, e.Name())
		if strings.EqualFold(e.Name(), ".git") {
			return id, false, fmt.Errorf("%s is a repository's own", p)
		}
		if e.IsDir() {
			sub, some, err := tree(fsys, p)
			if err != nil {
				return id, false, err
			}
			if some {
				rows = append(rows, row{e.Name() + "/", "40000 " + e.Name() + "\x00" + string(sub[:])})
			}
			continue
		}
		b, err := fs.ReadFile(fsys, p) // of a link or a pipe it is an error
		if err != nil {
			return id, false, err
		}
		i, err := e.Info()
		if err != nil {
			return id, false, err
		}
		mode := "100644"
		if i.Mode()&0o100 != 0 {
			mode = "100755"
		}
		sum := object("blob", b)
		rows = append(rows, row{e.Name(), mode + " " + e.Name() + "\x00" + string(sum[:])})
	}
	// git sorts a folder as if its name ended in a slash.
	sort.Slice(rows, func(i, j int) bool { return rows[i].sortedAs < rows[j].sortedAs })
	var b bytes.Buffer
	for _, r := range rows {
		b.WriteString(r.text)
	}
	return object("tree", b.Bytes()), len(rows) > 0, nil
}

// object is the id of a git object.
func object(kind string, b []byte) [sha1.Size]byte {
	h := sha1.New()
	fmt.Fprintf(h, "%s %d\x00", kind, len(b))
	h.Write(b)
	return [sha1.Size]byte(h.Sum(nil))
}

// hardening is passed as -c to git. It is what internal/gitws passes, as far as one rev-parse can need it.
var hardening = []string{
	"safe.bareRepository=explicit", // files of the design that look like a repository are not one
	"core.fsmonitor=false",
	"core.hooksPath=/dev/null",
	"core.attributesFile=/dev/null",
	"core.pager=cat",
	"protocol.allow=never",
	"fetch.bundleURI=", // a fetch copies from it before it asks for a protocol
}

// env is the whole environment of git: nothing is inherited.
var env = []string{
	"PATH=/usr/bin:/bin",
	"HOME=/nonexistent",
	"XDG_CONFIG_HOME=/nonexistent",
	"LC_ALL=C",
	"LANG=C",
	"TZ=UTC",
	"GIT_CONFIG_GLOBAL=/dev/null",
	"GIT_CONFIG_NOSYSTEM=1",
	"GIT_ATTR_NOSYSTEM=1",
	"GIT_TERMINAL_PROMPT=0",
	"GIT_NO_REPLACE_OBJECTS=1",
	"GIT_OPTIONAL_LOCKS=0",
	// In a partial clone git fetches an object that is missing, and the remote's address can be a program.
	// This list allows no protocol at all. Unlike protocol.allow, the repository can't add to it.
	"GIT_ALLOW_PROTOCOL=",
	"GIT_NO_LAZY_FETCH=1", // it doesn't begin to fetch; an older git may not know this one
}

// gitTime is for all units together.
const gitTime = 30 * time.Second

// committedTree asks git for the id of the tree rel, which begins with ./, at HEAD.
func committedTree(ctx context.Context, dir, rel string) (string, error) {
	prog, err := exec.LookPath("git")
	if err != nil {
		return "", errors.New("there is no git program")
	}
	args := []string{"--no-pager", "-C", dir}
	for _, c := range hardening {
		args = append(args, "-c", c)
	}
	cmd := exec.CommandContext(ctx, prog, append(args, "rev-parse", "--verify", "--end-of-options", "HEAD:"+rel)...)
	cmd.Env = env
	cmd.WaitDelay = time.Second
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return "", errors.New("it did not answer in time")
	}
	// git's own words differ with its version, so they are left out.
	if id := strings.TrimSpace(string(out)); err == nil && treeID.MatchString(id) {
		return id, nil
	}
	return "", errors.New("no repository, one that git does not trust or cannot read, or not committed")
}

// UnitsOf lists the units that a design's PLCs name, and then those of its section units. The time for git is for all
// together, and the applied check needs the first ones.
func UnitsOf(m *manifest.Manifest) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range m.Devices {
		if d.PLC != nil && d.PLC.Cuttle != nil && !seen[d.PLC.Cuttle.Unit] {
			seen[d.PLC.Cuttle.Unit] = true
			out = append(out, d.PLC.Cuttle.Unit)
		}
	}
	sort.Strings(out)
	var others []string
	for u := range m.Units {
		if !seen[u] {
			others = append(others, u)
		}
	}
	sort.Strings(others)
	return append(out, others...)
}

// ForDir loads the design in dir, which design reads, and returns the tree ids of its units. A
// design that does not load gives nil: gap.Run reports that error itself.
func ForDir(dir string, design fs.FS) map[string]gap.UnitTree {
	d, err := gap.LoadDesign(design)
	if err != nil {
		return nil
	}
	return in(dir, design, d.Site.Format(), UnitsOf(d.Site))
}
