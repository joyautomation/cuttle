package treetar

// The runner's end: Scan walks the agent's tree with
// ingest's no-follow rules, and Write packs what Scan took into the upload
// archive: result.json first, then tree/… as regular files only.
//
// The walk protects the runner's owner. A symlink the agent planted (say to
// ~/.ssh/id_ed25519) is never followed: it goes in Unsent, as do devices,
// FIFOs, sockets, hard links and anything that can't be read. What ingest
// skips (Skip paths and ELF files) is left out entirely: it is not a
// deletion on Cuttle's side.

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"
	"syscall"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// Unsent reasons.
const (
	WhySymlink    = "symlink"
	WhyHardlink   = "hardlink"
	WhyDevice     = "device"
	WhyFIFO       = "fifo"
	WhySocket     = "socket"
	WhyUnreadable = "unreadable"
	WhyOther      = "other"
	WhyKeyShaped  = "key-shaped"
)

const treePrefix = TreeDir + "/"

// UnsentEntry is a path the packer left out and Cuttle must keep at the
// parent's version (result.json "unsent").
type UnsentEntry struct {
	Path string `json:"path"`
	Why  string `json:"why"`
}

// packed is one regular file Scan took.
type packed struct {
	path string
	size int64
	exec bool
	dev  uint64
	ino  uint64
}

// Plan is a scanned tree, ready to be written.
type Plan struct {
	dir    string
	files  []packed
	Files  int64         // regular files under tree/
	Bytes  int64         // their content bytes
	Unsent []UnsentEntry // sorted by path
	Notes  []string      // paths left out entirely (too long to name even as unsent)
	deny   []byte        // LeaveOut's pattern: Write fails on a file that holds it
}

// Scan walks dir (the agent's tree, already stopped) without following any
// link. Only a failure to open dir itself is an error: everything else
// inside it becomes an Unsent entry. l holds the lease's path rules
// (CheckPath, the same check Unpack makes), so an honest tree never breaks
// a whole upload: a path outside them goes in Unsent instead. A zero
// PathBytes or ComponentBytes takes the default.
func Scan(dir string, l runnerapi.Limits) (*Plan, error) {
	fd, err := syscall.Open(dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return nil, fmt.Errorf("treetar: open the tree: %w", err)
	}
	s := &scanner{}
	s.dir(fd, "")
	p := &Plan{dir: dir}
	p.files, p.Unsent = s.files, s.unsent
	def := runnerapi.DefaultLimits()
	if l.PathBytes <= 0 {
		l.PathBytes = def.PathBytes
	}
	if l.ComponentBytes <= 0 {
		l.ComponentBytes = def.ComponentBytes
	}
	p.trimLong(l)
	for _, f := range p.files {
		p.Files++
		p.Bytes += f.size
	}
	sort.Slice(p.Unsent, func(i, j int) bool { return p.Unsent[i].Path < p.Unsent[j].Path })
	return p, nil
}

type scanner struct {
	files  []packed
	unsent []UnsentEntry
}

func join(rel, name string) string {
	if rel == "" {
		return name
	}
	return rel + "/" + name
}

func (s *scanner) skip(p, why string) { s.unsent = append(s.unsent, UnsentEntry{Path: p, Why: why}) }

// dir walks one open directory and closes fd.
func (s *scanner) dir(fd int, rel string) {
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	names, err := f.Readdirnames(-1)
	if err != nil {
		if rel != "" {
			s.skip(rel, WhyUnreadable)
		}
		return
	}
	sort.Strings(names)
	for _, name := range names {
		p := join(rel, name)
		if Skip(p) {
			continue
		}
		var st syscall.Stat_t
		if err := fstatat(fd, name, &st); err != nil {
			s.skip(p, WhyUnreadable)
			continue
		}
		switch st.Mode & syscall.S_IFMT {
		case syscall.S_IFDIR:
			cfd, err := syscall.Openat(fd, name, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				s.skip(p, WhyUnreadable)
				continue
			}
			s.dir(cfd, p)
		case syscall.S_IFREG:
			if st.Nlink > 1 {
				s.skip(p, WhyHardlink)
				continue
			}
			head, why := readHead(fd, name, &st)
			if why != "" {
				s.skip(p, why)
				continue
			}
			if IsELF(head) {
				continue // a built binary: ingest skips it too
			}
			s.files = append(s.files, packed{path: p, size: st.Size, exec: st.Mode&0o100 != 0, dev: uint64(st.Dev), ino: st.Ino})
		case syscall.S_IFLNK:
			s.skip(p, WhySymlink)
		case syscall.S_IFCHR, syscall.S_IFBLK:
			s.skip(p, WhyDevice)
		case syscall.S_IFIFO:
			s.skip(p, WhyFIFO)
		case syscall.S_IFSOCK:
			s.skip(p, WhySocket)
		default:
			s.skip(p, WhyOther)
		}
	}
}

// openFile opens name in dirfd with no link followed and checks it is the
// regular file st describes.
func openFile(dirfd int, name string, st *syscall.Stat_t) (*os.File, bool) {
	fd, err := syscall.Openat(dirfd, name, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC|syscall.O_NOCTTY, 0)
	if err != nil {
		return nil, false
	}
	f := os.NewFile(uintptr(fd), name)
	var got syscall.Stat_t
	if err := syscall.Fstat(fd, &got); err != nil || got.Mode&syscall.S_IFMT != syscall.S_IFREG ||
		got.Dev != st.Dev || got.Ino != st.Ino || got.Nlink > 1 || got.Size != st.Size {
		f.Close()
		return nil, false
	}
	return f, true
}

// readHead reads the first bytes of a file, enough for IsELF.
func readHead(dirfd int, name string, st *syscall.Stat_t) ([]byte, string) {
	f, ok := openFile(dirfd, name, st)
	if !ok {
		return nil, WhyUnreadable
	}
	defer f.Close()
	head := make([]byte, 4)
	n, err := io.ReadFull(f, head)
	if err != nil && !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrUnexpectedEOF) {
		return nil, WhyUnreadable
	}
	return head[:n], ""
}

// ErrPathHolds is LeaveOut's refusal of a tree in which a path (not a
// file's content) holds the pattern.
var ErrPathHolds = errors.New("treetar: a path in the tree holds the left-out pattern, so nothing is sent (its path would go up)")

// LeaveOut moves every file Scan took that holds pattern into Unsent,
// with why (subscription mode leaves out a file holding a setup-token's
// prefix). Write then also refuses, with ErrChanged, a file
// that holds it by the time it is written, so a file changed between the
// two is never sent. Only an unreadable file is an error.
func (p *Plan) LeaveOut(pattern []byte, why string) error {
	if len(pattern) == 0 {
		return errors.New("treetar: LeaveOut needs a pattern")
	}
	root, err := syscall.Open(p.dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("treetar: open the tree: %w", err)
	}
	defer syscall.Close(root)
	// A path that holds the pattern can't be left out: its path would go
	// up in Unsent (or Notes). The whole pack is refused instead.
	for _, f := range p.files {
		if bytes.Contains([]byte(f.path), pattern) {
			return ErrPathHolds
		}
	}
	for _, u := range p.Unsent {
		if bytes.Contains([]byte(u.Path), pattern) {
			return ErrPathHolds
		}
	}
	for _, n := range p.Notes {
		if bytes.Contains([]byte(n), pattern) {
			return ErrPathHolds
		}
	}
	kept := p.files[:0]
	for _, f := range p.files {
		has, err := p.holds(root, f, pattern)
		if err != nil {
			return err
		}
		if has {
			p.Unsent = append(p.Unsent, UnsentEntry{Path: f.path, Why: why})
			p.Files--
			p.Bytes -= f.size
			continue
		}
		kept = append(kept, f)
	}
	p.files = kept
	p.deny = pattern
	sort.Slice(p.Unsent, func(i, j int) bool { return p.Unsent[i].Path < p.Unsent[j].Path })
	return nil
}

// holds reports whether the file f holds pattern.
func (p *Plan) holds(root int, f packed, pattern []byte) (bool, error) {
	file, err := p.open(root, f)
	if err != nil {
		return false, err
	}
	defer file.Close()
	m := &matcher{pattern: pattern}
	if _, err := io.Copy(m, io.LimitReader(file, f.size)); err != nil {
		return false, err
	}
	return m.found, nil
}

// matcher is a writer that notes whether pattern went through it, across
// write boundaries.
type matcher struct {
	pattern []byte
	tail    []byte // the last len(pattern)-1 bytes written
	found   bool
}

func (m *matcher) Write(b []byte) (int, error) {
	if m.found {
		return len(b), nil
	}
	buf := append(m.tail, b...)
	if bytes.Contains(buf, m.pattern) {
		m.found = true
	}
	keep := min(len(m.pattern)-1, len(buf))
	m.tail = append(m.tail[:0], buf[len(buf)-keep:]...)
	return len(b), nil
}

// trimLong takes out every entry whose path breaks the path rules. Each
// goes in Unsent at its deepest ancestor that passes the rules and holds no
// packed file (an unsent directory keeps the parent's whole subtree on
// Cuttle's side, and an unsent path above a packed file breaks the upload).
// With no such ancestor it is left out with a note: a path that long can't
// be on main either, so leaving it out deletes nothing.
func (p *Plan) trimLong(l runnerapi.Limits) {
	fits := func(path string) bool { return CheckPath(path, l) == nil }
	var cut []string
	files := p.files[:0]
	for _, f := range p.files {
		if fits(f.path) {
			files = append(files, f)
		} else {
			cut = append(cut, f.path)
		}
	}
	p.files = files
	unsent := []UnsentEntry{}
	for _, u := range p.Unsent {
		if fits(u.Path) {
			unsent = append(unsent, u)
		} else {
			cut = append(cut, u.Path)
		}
	}
	if len(cut) == 0 {
		return
	}
	// Every directory that holds a packed file.
	holds := map[string]bool{}
	for _, f := range p.files {
		for d := parent(f.path); d != ""; d = parent(d) {
			holds[d] = true
		}
	}
	at := map[string]bool{}
	for _, c := range cut {
		a := parent(c)
		for a != "" && (!fits(a) || holds[a]) {
			a = parent(a)
		}
		if a == "" {
			p.Notes = append(p.Notes, fmt.Sprintf("left out a path too long or deep to send: %.200s…", c))
			continue
		}
		at[a] = true
	}
	under := func(path string) bool {
		for a := range at {
			if path == a || strings.HasPrefix(path, a+"/") {
				return true
			}
		}
		return false
	}
	kept := unsent[:0]
	for _, u := range unsent {
		if !under(u.Path) {
			kept = append(kept, u)
		}
	}
	for a := range at {
		// An ancestor under another chosen one is covered by it.
		covered := false
		for b := range at {
			covered = covered || strings.HasPrefix(a, b+"/")
		}
		if !covered {
			kept = append(kept, UnsentEntry{Path: a, Why: WhyOther})
		}
	}
	p.Unsent = kept
}

func parent(p string) string {
	if i := strings.LastIndexByte(p, '/'); i >= 0 {
		return p[:i]
	}
	return ""
}

// ErrChanged is a file that changed between Scan and Write: the tree must
// be still (its agent stopped) while it is packed.
var ErrChanged = errors.New("treetar: the tree changed while it was packed")

// Write writes the archive: result first (as result.json), then every file
// Scan took, under tree/. Headers carry only the name, the type, the size
// and the mode (0644, or 0755 with the owner's execute bit): no owner, no
// time, so the only PAX record Go may add is the path.
func (p *Plan) Write(w io.Writer, result []byte) error {
	tw := tar.NewWriter(w)
	if err := writeResult(tw, result); err != nil {
		return err
	}
	root, err := syscall.Open(p.dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("treetar: open the tree: %w", err)
	}
	defer syscall.Close(root)
	for _, f := range p.files {
		if err := p.writeFile(tw, root, f); err != nil {
			return err
		}
	}
	return tw.Close()
}

// WriteResult writes an archive that holds result.json alone: the upload
// of a round whose result has error set, which Cuttle ends without a tree.
func WriteResult(w io.Writer, result []byte) error {
	tw := tar.NewWriter(w)
	if err := writeResult(tw, result); err != nil {
		return err
	}
	return tw.Close()
}

func writeResult(tw *tar.Writer, result []byte) error {
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: ResultName, Size: int64(len(result)), Mode: 0o644}); err != nil {
		return err
	}
	_, err := tw.Write(result)
	return err
}

func (p *Plan) writeFile(tw *tar.Writer, root int, f packed) error {
	file, err := p.open(root, f)
	if err != nil {
		return err
	}
	defer file.Close()
	mode := int64(0o644)
	if f.exec {
		mode = 0o755
	}
	if err := tw.WriteHeader(&tar.Header{Typeflag: tar.TypeReg, Name: treePrefix + f.path, Size: f.size, Mode: mode}); err != nil {
		return err
	}
	var w io.Writer = tw
	var m *matcher
	if p.deny != nil {
		m = &matcher{pattern: p.deny}
		w = io.MultiWriter(tw, m)
	}
	n, err := io.Copy(w, io.LimitReader(file, f.size))
	if err != nil {
		return err
	}
	if n != f.size || (m != nil && m.found) {
		return fmt.Errorf("%w: %s", ErrChanged, f.path)
	}
	var extra [1]byte
	if m, _ := file.Read(extra[:]); m > 0 {
		return fmt.Errorf("%w: %s", ErrChanged, f.path)
	}
	return nil
}

// open opens the file f under root, walking down component by component
// with no link followed at any level, and checks it is still the file Scan
// saw.
func (p *Plan) open(root int, f packed) (*os.File, error) {
	parts := strings.Split(f.path, "/")
	dirfd := root
	for _, c := range parts[:len(parts)-1] {
		fd, err := syscall.Openat(dirfd, c, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
		if dirfd != root {
			syscall.Close(dirfd)
		}
		if err != nil {
			return nil, fmt.Errorf("%w: %s", ErrChanged, f.path)
		}
		dirfd = fd
	}
	if dirfd != root {
		defer syscall.Close(dirfd)
	}
	st := syscall.Stat_t{Dev: f.dev, Ino: f.ino, Size: f.size}
	file, ok := openFile(dirfd, parts[len(parts)-1], &st)
	if !ok {
		return nil, fmt.Errorf("%w: %s", ErrChanged, f.path)
	}
	return file, nil
}

// oPath is Linux's O_PATH, which syscall leaves out on amd64. It is the
// same on every architecture Cuttle builds for (amd64, arm64); a test
// checks it against x/sys.
const oPath = 0x200000

// fstatat is lstat relative to dirfd, from the standard library alone
// (treetar imports nothing outside it but runnerapi): an O_PATH|O_NOFOLLOW
// handle names a symlink itself, needs no read permission and never blocks
// on a FIFO, and fstat on it is the entry's own stat.
func fstatat(dirfd int, name string, st *syscall.Stat_t) error {
	fd, err := syscall.Openat(dirfd, name, oPath|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer syscall.Close(fd)
	return syscall.Fstat(fd, st)
}
