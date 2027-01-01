// Package designtree computes the git tree id of each cuttle unit of a design folder, for the
// gap report's applied-tree check (docs/GAP-REPORT.md 3a). The id comes from the committed
// tree (`git rev-parse HEAD:./cuttle/units/<unit>`), never from the working folder, so it is
// what cuttle sees when it ingests the commit. The gap package is pure and cannot run git; the
// CLIs call this and hand the answer to gap.Run.
package designtree

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/joyautomation/reef/internal/gap"
	"github.com/joyautomation/reef/internal/manifest"
)

var treeID = regexp.MustCompile(`^[0-9a-f]{40}$`)

// Units returns the tree id of designDir/cuttle/units/<unit> at HEAD for each unit. A unit git
// cannot answer for (no git, not a repository, not committed, or changed since the commit) gets
// a Problem and no id: the applied check can then never pass, and the folder is never hashed
// instead.
func Units(designDir string, units []string) map[string]gap.UnitTree {
	out := map[string]gap.UnitTree{}
	for _, u := range units {
		out[u] = one(designDir, u)
	}
	return out
}

func one(designDir, unit string) gap.UnitTree {
	if !manifest.ValidCuttleName(unit) {
		return gap.UnitTree{Problem: "not a unit name"}
	}
	rel := "./" + manifest.CuttleUnitDir(unit)
	id, err := git(designDir, "rev-parse", "--verify", "--end-of-options", "HEAD:"+rel)
	id = strings.TrimSpace(id)
	if err != nil {
		return gap.UnitTree{Problem: "git cannot give the committed tree of " + rel + " (" + err.Error() + ")"}
	}
	if !treeID.MatchString(id) {
		return gap.UnitTree{Problem: "git answered " + fmt.Sprintf("%.20q", id) + ", not a tree id"}
	}
	dirty, err := git(designDir, "status", "--porcelain", "--untracked-files=all", "--", rel)
	if err != nil {
		return gap.UnitTree{Problem: "git status failed (" + err.Error() + ")"}
	}
	if strings.TrimSpace(dirty) != "" {
		return gap.UnitTree{Problem: rel + " has changes that are not committed"}
	}
	return gap.UnitTree{ID: id}
}

func git(dir string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", append([]string{"-C", dir}, args...)...)
	// GIT_DIR, GIT_WORK_TREE, GIT_INDEX_FILE and the like would point git at another repository.
	for _, kv := range os.Environ() {
		if !strings.HasPrefix(kv, "GIT_") {
			cmd.Env = append(cmd.Env, kv)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_CONFIG_NOSYSTEM=1")
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(errb.String())
		if len(msg) > 120 {
			msg = msg[:120]
		}
		if msg == "" {
			msg = err.Error()
		}
		return "", fmt.Errorf("%s", msg)
	}
	return out.String(), nil
}

// UnitsOf lists the cuttle units a design's PLCs name.
func UnitsOf(m *manifest.Manifest) []string {
	seen := map[string]bool{}
	var out []string
	for _, d := range m.Devices {
		if d.PLC != nil && d.PLC.Cuttle != nil && !seen[d.PLC.Cuttle.Unit] {
			seen[d.PLC.Cuttle.Unit] = true
			out = append(out, d.PLC.Cuttle.Unit)
		}
	}
	return out
}

// ForDir loads the design in dir and returns the tree ids of the units its PLCs name. A design
// that does not load gives nil: gap.Run reports that error itself.
func ForDir(dir string) map[string]gap.UnitTree {
	d, err := gap.LoadDesign(os.DirFS(dir))
	if err != nil {
		return nil
	}
	return Units(dir, UnitsOf(d.Site))
}
