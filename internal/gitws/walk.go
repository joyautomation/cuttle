package gitws

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"unicode"
	"unicode/utf8"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/builder"
	"github.com/joyautomation/cuttle/internal/treetar"
)

type hasher = hash.Hash

func newSHA1() hasher   { return sha1.New() }
func newSHA256() hasher { return sha256.New() }

// blobID is git's object id for a blob with this content.
func (r *Repo) blobID(data []byte) string {
	h := r.hash()
	fmt.Fprintf(h, "blob %d\x00", len(data))
	h.Write(data)
	return hex.EncodeToString(h.Sum(nil))
}

// Git file modes Cuttle writes. Anything else on main (a symlink, a
// submodule) is never exported and never touched by ingest.
const (
	modeFile = "100644"
	modeExec = "100755"
)

// badName says why one path component can't enter the repo, or "". Git's
// own rules (verify_path with core.protectNTFS) refuse .git in its NTFS
// spellings; these are refused here first, case-insensitively, so they
// come back as a Refusal and never as a failed ingest. Control characters,
// backslashes and invalid UTF-8 are refused because the path is shown on
// the card and passed to other tools.
func badName(name string) string {
	if name == "" || name == "." || name == ".." {
		return "not a file name"
	}
	if !utf8.ValidString(name) {
		return "a name that isn't UTF-8"
	}
	for _, c := range name {
		if c < 0x20 || c == 0x7f || c == '\\' || c == ':' {
			return "a control character, backslash or colon in the name"
		}
		// Format characters (bidi overrides, zero-width) and line or
		// paragraph separators make a path read as another on the card.
		if invisible(c) {
			return "an invisible or reordering character in the name"
		}
	}
	trim := strings.ToLower(strings.TrimRight(name, ". "))
	switch trim {
	case ".git", "git~1":
		return "a .git"
	case ".gitmodules", "gitmod~1":
		return "a .gitmodules"
	}
	return ""
}

// badPath checks every component of a slash path.
func badPath(p string) string {
	for _, c := range strings.Split(p, "/") {
		if why := badName(c); why != "" {
			return why
		}
	}
	return ""
}

// inCuttle reports whether p is under .cuttle/: Cuttle's own records,
// never exported to anyone and never taken from an agent.
func inCuttle(p string) bool { return p == ".cuttle" || strings.HasPrefix(p, ".cuttle/") }

// walked is one regular file ingest read.
type walked struct {
	path string
	mode string
	data []byte
	size int // of the file, also when data isn't kept
	oid  string
}

// walker reads an agent's tree without following any link. It holds a
// directory fd at every level and opens each entry relative to it with
// O_NOFOLLOW, then checks the opened fd is the regular file it lstat'ed.
type walker struct {
	ctx        context.Context
	r          *Repo
	base       map[string]entry // the parent's tree: a file the same as there keeps no bytes
	files      map[string]walked
	refused    []builder.Refusal
	refRaw     []string // every refused path, as it is on disk: the parent's entries at or under one stay
	skipped    []string // tool output (Skip) and built binaries: neither taken nor refused, and the parent's entries there stay
	unexpected []string // the skipped that aren't known tool output (built binaries)
	questions  []walked // every QUESTIONS.md, at any depth: top level first, then by path
	plan       string   // builder.PlanFile at the top, when the parent has no file of that name
	total      int64
	n          int
}

// errTooBig is a tree over the total size or entry count: the ingest fails
// rather than guess which files are missing.
var errTooBig = errors.New("the agent's tree is over the size or file count limit")

func (r *Repo) walk(ctx context.Context, dir string, base map[string]entry, pre []builder.Refusal) (*walker, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("open the agent's tree: %w", err)
	}
	w := &walker{ctx: ctx, r: r, base: base, files: map[string]walked{}}
	for _, x := range pre {
		w.refuse(x.Path, x.Why)
	}
	err = w.dir(fd, "", 0)
	sort.Slice(w.refused, func(i, j int) bool { return w.refused[i].Path < w.refused[j].Path })
	return w, err
}

func (w *walker) refuse(p, why string) {
	w.refused = append(w.refused, builder.Refusal{Path: shown(p), Why: why})
	w.refRaw = append(w.refRaw, p)
}

func join(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

// invisible reports a character that can make a name read as another:
// controls (C0 and C1), format characters (bidi overrides, zero-width)
// and line or paragraph separators.
func invisible(c rune) bool {
	return unicode.In(c, unicode.Cc, unicode.Cf, unicode.Zl, unicode.Zp)
}

// shown is a name made safe to show: a refused name may hold anything,
// so one with an invisible character is escaped whole.
func shown(p string) string {
	if utf8.ValidString(p) && !strings.ContainsFunc(p, invisible) {
		return p
	}
	q := strconv.QuoteToASCII(p)
	return q[1 : len(q)-1]
}

// dir walks one open directory; it closes fd.
func (w *walker) dir(fd int, rel string, depth int) error {
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	// Read in batches, counting against the cap as we go: a directory of
	// millions of entries fails at the cap, not after they are all read.
	var names []string
	for {
		batch, err := f.Readdirnames(512)
		names = append(names, batch...)
		if w.n+len(names) > w.r.MaxFiles {
			return errTooBig
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			w.refuse(rel, "a directory that can't be read")
			return nil
		}
	}
	sort.Strings(names)
	for _, name := range names {
		if err := w.ctx.Err(); err != nil {
			return err
		}
		w.n++
		if w.n > w.r.MaxFiles {
			return errTooBig
		}
		p := join(rel, name)
		if Skip(p) {
			w.skipped = append(w.skipped, p)
			continue
		}
		var st syscall.Stat_t
		if err := fstatat(fd, name, &st); err != nil {
			w.refuse(p, "can't be read")
			continue
		}
		if why := badName(name); why != "" {
			w.refuse(p, why)
			continue
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			if depth+1 > w.r.MaxDepth {
				w.refuse(p, "nested too deep")
				continue
			}
			cfd, err := syscall.Openat(fd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				w.refuse(p, "a directory that can't be read")
				continue
			}
			if err := w.dir(cfd, p, depth+1); err != nil {
				return err
			}
		case syscall.S_IFREG:
			top := name == "QUESTIONS.md" // at any depth: the agent may put it in a unit's folder
			// A repo's own file of that name is a file like any other.
			_, own := w.base[p]
			plan := p == builder.PlanFile && !own
			max := w.r.MaxFile
			if top {
				max = w.r.MaxQuestions
			} else if plan {
				max = builder.MaxPlanFile
			}
			data, why := w.file(fd, name, &st, max)
			if why != "" {
				w.refuse(p, why)
				continue
			}
			w.total += int64(len(data))
			if w.total > w.r.MaxTotal {
				return errTooBig
			}
			mode := modeFile
			if st.Mode&0o111 != 0 {
				mode = modeExec
			}
			x := walked{path: p, mode: mode, data: data, size: len(data)}
			if top {
				w.questions = append(w.questions, x)
				continue
			}
			if plan {
				w.plan = strings.ToValidUTF8(string(data), "\uFFFD")
				continue
			}
			if treetar.IsELF(data) {
				w.skipped = append(w.skipped, p) // a built binary
				w.unexpected = append(w.unexpected, p)
				continue
			}
			x.oid = w.r.blobID(data)
			if b, ok := w.base[p]; ok && b.oid == x.oid {
				x.data = nil // unchanged: git has it
			} else if textFile(p) && (bytes.IndexByte(data, 0) >= 0 || !utf8.Valid(data)) {
				// A changed text file: git would show it as binary, or cut
				// it, and a payload could hide there. Text is text.
				// One already on main, untouched, is left be.
				w.refuse(p, "a text file with a NUL byte or invalid UTF-8")
				continue
			}
			w.files[p] = x
		case syscall.S_IFLNK:
			w.refuse(p, "a symlink")
		default:
			w.refuse(p, "not a regular file")
		}
	}
	return nil
}

// textExts are the files that must be UTF-8 text with no NUL.
var textExts = map[string]bool{
	".st": true, ".fbd": true, ".yaml": true, ".yml": true, ".json": true, ".js": true, ".mjs": true,
	".cjs": true, ".ts": true, ".svelte": true, ".css": true, ".html": true, ".md": true, ".txt": true,
	".csv": true, ".svg": true, ".toml": true, ".xml": true, ".py": true, ".go": true, ".sh": true, ".ld": true,
}

func textFile(p string) bool { return textExts[strings.ToLower(path.Ext(p))] }

// file reads one regular file by name in dirfd, or says why not.
func (w *walker) file(dirfd int, name string, st *syscall.Stat_t, max int64) ([]byte, string) {
	if st.Nlink > 1 {
		return nil, "a hard link"
	}
	if st.Size > max {
		return nil, "over the size limit"
	}
	fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, "can't be read"
	}
	f := os.NewFile(uintptr(fd), name)
	defer f.Close()
	var got syscall.Stat_t
	if err := syscall.Fstat(fd, &got); err != nil || got.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		got.Dev != st.Dev || got.Ino != st.Ino || got.Nlink > 1 {
		return nil, "changed while it was read"
	}
	data, err := io.ReadAll(io.LimitReader(f, max+1))
	if err != nil {
		return nil, "can't be read"
	}
	if int64(len(data)) > max {
		return nil, "over the size limit"
	}
	return data, ""
}

// Skip reports whether p is tool output that ingest never takes and never
// reads as a deletion. The list lives in treetar, so the runner's packer
// leaves out exactly the same paths.
func Skip(p string) bool { return treetar.Skip(p) }

// keptAt reports whether p, or a directory above it, was refused or
// skipped: the parent's entry there stays as it was.
func (w *walker) keptAt(p string) bool {
	for _, d := range w.skipped {
		if p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	for _, d := range w.refRaw {
		if d == "" || p == d || strings.HasPrefix(p, d+"/") {
			return true
		}
	}
	return false
}

// fstatat is lstat of name in dirfd.
func fstatat(dirfd int, name string, st *syscall.Stat_t) error {
	var u unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &u, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	*st = syscall.Stat_t{Dev: u.Dev, Ino: u.Ino, Nlink: u.Nlink, Mode: u.Mode, Size: u.Size}
	return nil
}
