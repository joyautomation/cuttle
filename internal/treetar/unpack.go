package treetar

import (
	"archive/tar"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"hash"
	"io"
	"os"
	"path"
	"sort"
	"strings"
	"syscall"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// Archive layout: result.json first, then everything under tree/.
const (
	ResultName = "result.json"
	TreeDir    = "tree"
)

// Refused is a path the unpacker didn't write, and why: it keeps the
// parent's version at ingest and is flagged refused.
type Refused struct {
	Path string // relative to the tree
	Why  string
}

// Unpacked is what a good upload held.
type Unpacked struct {
	Result  runnerapi.Result
	SHA256  string    // hex, of the body exactly as it came over the wire
	Refused []Refused // over the size cap, too deep; sorted by path
	Files   int       // regular files under tree/, refused ones included
	Bytes   int64     // their bytes
}

// Error is Unpack's failure, in the upload's answer classes:
// incomplete and no_space are retried with the same bytes; bad_upload and
// too_large end the round.
type Error struct {
	Code   string // runnerapi.CodeIncomplete, CodeNoSpace, CodeBadUpload or CodeTooLarge
	Detail string
	Err    error // the cause, for the log; never shown
}

func (e *Error) Error() string {
	if e.Err != nil {
		return e.Code + ": " + e.Detail + ": " + e.Err.Error()
	}
	return e.Code + ": " + e.Detail
}

func (e *Error) Unwrap() error { return e.Err }

// Terminal reports whether the round ends on this error.
func (e *Error) Terminal() bool {
	return e.Code == runnerapi.CodeBadUpload || e.Code == runnerapi.CodeTooLarge
}

func bad(format string, a ...any) *Error {
	return &Error{Code: runnerapi.CodeBadUpload, Detail: fmt.Sprintf(format, a...)}
}

func tooLarge(format string, a ...any) *Error {
	return &Error{Code: runnerapi.CodeTooLarge, Detail: fmt.Sprintf(format, a...)}
}

func incomplete(detail string, err error) *Error {
	return &Error{Code: runnerapi.CodeIncomplete, Detail: detail, Err: err}
}

// CheckPath applies the archive's path rules to p, a path relative to the
// tree (after "tree/"): /-separated and relative, at most PathMax bytes,
// each component at most ComponentMax bytes, and no empty, "." or ".."
// component and no NUL. Ingest's name rules (.git, control characters and
// the rest) are not checked here: ingest refuses such a path and keeps the
// parent's version. Pack and Unpack share it.
func CheckPath(p string, l runnerapi.Limits) error {
	if p == "" || len(p) > l.PathBytes {
		return fmt.Errorf("a path of %d bytes (1 to %d)", len(p), l.PathBytes)
	}
	if strings.HasPrefix(p, "/") || strings.ContainsRune(p, 0) {
		return errors.New("a leading / (an absolute path or an empty component), or a NUL")
	}
	for _, c := range strings.Split(p, "/") {
		if c == "" || c == "." || c == ".." {
			return errors.New("an empty, . or .. component")
		}
		if len(c) > l.ComponentBytes {
			return fmt.Errorf("a component over %d bytes", l.ComponentBytes)
		}
	}
	return nil
}

// Depth is the number of components of p.
func Depth(p string) int { return strings.Count(p, "/") + 1 }

// Options are Unpack's limits and its free-space probe.
type Options struct {
	Limits runnerapi.Limits
	Gzip   bool // the body has Content-Encoding: gzip
	// Free reports the free bytes on the destination's file system. Unpack
	// stops with no_space when it drops below MinFree. Nil: not checked.
	Free    func() (int64, error)
	MinFree int64
}

// checkEvery is how many written bytes pass between free-space checks.
const checkEvery = 8 << 20

// wire hashes and counts the body as it came over the wire, capped at
// StreamBytes.
type wire struct {
	r   io.Reader
	h   hash.Hash
	n   int64
	max int64
	err error // the first error from r that isn't io.EOF
}

var errWireCap = errors.New("the body is over its cap")

func (w *wire) Read(p []byte) (int, error) {
	if w.n > w.max {
		return 0, errWireCap
	}
	n, err := w.r.Read(p)
	w.h.Write(p[:n])
	w.n += int64(n)
	if err != nil && err != io.EOF && w.err == nil {
		w.err = err
	}
	if w.n > w.max {
		return n, errWireCap
	}
	return n, err
}

// decoded counts the decoded stream tar reads, caps it, and captures the
// 1,024 bytes from a set offset, so the end-of-archive marker can be
// checked: Go's tar reader returns io.EOF for an archive cut at a block
// boundary, with no marker at all.
type decoded struct {
	r       io.Reader
	n       int64
	max     int64
	from    int64 // capture from here
	capture []byte
	eof     bool
	err     error
}

var errDecodedCap = errors.New("the decoded stream is over its cap")

func (d *decoded) Read(p []byte) (int, error) {
	if d.n > d.max {
		return 0, errDecodedCap
	}
	n, err := d.r.Read(p)
	start := d.n
	d.n += int64(n)
	if lo, hi := max(start, d.from), min(d.n, d.from+1024); lo < hi {
		d.capture = append(d.capture, p[lo-start:hi-start]...)
	}
	if err == io.EOF {
		d.eof = true
	} else if err != nil && d.err == nil {
		d.err = err
	}
	if d.n > d.max {
		return n, errDecodedCap
	}
	return n, err
}

func (d *decoded) expectMarkerAt(off int64) { d.from, d.capture = off, d.capture[:0] }

func (d *decoded) markerSeen() bool {
	if len(d.capture) != 1024 {
		return false
	}
	for _, b := range d.capture {
		if b != 0 {
			return false
		}
	}
	return true
}

func pad(n int64) int64 { return (n + 511) &^ 511 }

// Unpack reads one upload from body into dst, a fresh,
// empty 0700 directory that becomes the round's tree. Nothing in it is
// followed: every file is created through an os.Root, O_EXCL, at 0644 or
// 0755, and every directory at 0700. The caps apply to the bytes as they
// arrive. The body is read to its end, so SHA256 covers all of it.
//
// On an error the caller removes dst. An *Error says which answer to give;
// any other error is the server's own (a write that failed).
func Unpack(body io.Reader, dst string, opt Options) (Unpacked, error) {
	l := opt.Limits
	root, err := os.OpenRoot(dst)
	if err != nil {
		return Unpacked{}, err
	}
	defer root.Close()

	w := &wire{r: body, h: sha256.New(), max: l.StreamBytes}
	var src io.Reader = w
	if opt.Gzip {
		zr, err := gzip.NewReader(w)
		if err != nil {
			return Unpacked{}, classify(w, nil, err, "the gzip header")
		}
		zr.Multistream(false)
		src = zr
	}
	d := &decoded{r: src, max: l.StreamBytes}
	u := &unpacker{root: root, opt: opt, d: d, files: map[string]bool{}, dirs: map[string]bool{}}
	if err := noSpace(u.run()); err != nil {
		var e *Error
		if errors.As(err, &e) && e.Code == runnerapi.CodeBadUpload && (w.err != nil || d.err != nil) {
			// A parse error after the wire failed is the cut, not the
			// archive.
			return Unpacked{}, incomplete("the body was cut off", errors.Join(w.err, d.err))
		}
		return Unpacked{}, err
	}
	// Read the rest: the record's padding, the gzip trailer (checked by
	// the gzip reader at its EOF), and anything after, all through the
	// caps and the hash.
	if _, err := io.Copy(io.Discard, d); err != nil {
		return Unpacked{}, classify(w, d, err, "after the end of the archive")
	}
	if opt.Gzip {
		if _, err := io.Copy(io.Discard, w); err != nil {
			return Unpacked{}, classify(w, d, err, "after the gzip stream")
		}
	}
	if err := noSpace(u.sync()); err != nil {
		return Unpacked{}, err
	}
	sort.Slice(u.refused, func(i, j int) bool { return u.refused[i].Path < u.refused[j].Path })
	return Unpacked{Result: u.result, SHA256: hex.EncodeToString(w.h.Sum(nil)), Refused: u.refused,
		Files: u.nfiles, Bytes: u.nbytes}, nil
}

// noSpace turns a write that failed on a full disk into no_space, so the
// runner retries and the lease's deadline moves on, as when the free-space
// check stops it.
func noSpace(err error) error {
	if errors.Is(err, syscall.ENOSPC) || errors.Is(err, syscall.EDQUOT) {
		return &Error{Code: runnerapi.CodeNoSpace, Detail: "Cuttle's disk is full"}
	}
	return err
}

// classify turns a read error into an answer: a cap is too_large, a
// stream that ended or failed early is incomplete, a gzip that doesn't
// check is bad_upload.
func classify(w *wire, d *decoded, err error, where string) error {
	switch {
	case errors.Is(err, errWireCap) || errors.Is(err, errDecodedCap):
		return tooLarge("the stream is over %d bytes", w.max)
	case errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.EOF) || w.err != nil || (d != nil && d.err != nil && !errors.Is(d.err, gzip.ErrChecksum) && !errors.Is(d.err, gzip.ErrHeader)):
		return incomplete("the body was cut off ("+where+")", err)
	case errors.Is(err, gzip.ErrChecksum) || errors.Is(err, gzip.ErrHeader):
		return bad("the gzip stream doesn't check (%s)", where)
	}
	return incomplete("the body could not be read ("+where+")", err)
}

type unpacker struct {
	root    *os.Root
	opt     Options
	d       *decoded
	result  runnerapi.Result
	files   map[string]bool // regular files under tree/, by tree path
	dirs    map[string]bool // directories under tree/ (made or implied)
	madeDir []string
	refused []Refused
	entries int
	nfiles  int
	kept    int // files written: nfiles less the refused
	nbytes  int64
	written int64
	nextChk int64
}

func (u *unpacker) run() error {
	l := u.opt.Limits
	tr := tar.NewReader(u.d)
	first := true
	var dataEnd int64 // where the end marker must be, after the last entry
	for {
		u.d.expectMarkerAt(dataEnd)
		h, err := tr.Next()
		if err == io.EOF {
			if !u.d.markerSeen() {
				return incomplete("no end-of-archive marker", u.d.err)
			}
			break
		}
		if err != nil {
			if errors.Is(err, errDecodedCap) || errors.Is(err, errWireCap) {
				return tooLarge("the stream is over %d bytes", l.StreamBytes)
			}
			if errors.Is(err, io.ErrUnexpectedEOF) || u.d.err != nil {
				return incomplete("the body was cut off", err)
			}
			return bad("a tar header doesn't parse")
		}
		// A directory is header-only: the reader skips no data for it,
		// whatever its size field says.
		size := h.Size
		if h.Typeflag == tar.TypeDir {
			size = 0
		}
		dataEnd = u.d.n + pad(size)
		if err := u.entry(tr, h, first); err != nil {
			return err
		}
		first = false
	}
	if first {
		return bad("an empty archive")
	}
	if u.kept == 0 && u.result.Error == "" {
		// An empty tree would read as deleting everything, and the
		// builder reads it as no upload at all. Refused files (too big,
		// too deep) don't count: they write nothing. A result that says
		// the agent failed to run is never ingested, so its tree may be
		// empty: the round ends with the runner's reason and figures.
		if u.nfiles > 0 {
			return bad("every file under tree/ was refused")
		}
		return bad("no regular file under tree/")
	}
	r := u.result
	if r.Files != u.nfiles || r.Bytes != u.nbytes {
		return bad("result.json says %d files and %d bytes; the archive holds %d and %d", r.Files, r.Bytes, u.nfiles, u.nbytes)
	}
	// unsent: the path rules; never a path in the archive (a file, or a
	// directory, which every file's parents are: so never above a file);
	// and never below a file. Below a directory is the usual case (a
	// symlink beside the files of its directory).
	for _, x := range r.Unsent {
		if err := CheckPath(x.Path, l); err != nil {
			return bad("unsent %q: %v", cut(x.Path, 200), err)
		}
		if u.files[x.Path] || u.dirs[x.Path] {
			return bad("unsent %q is also in the archive, or above a path in it", cut(x.Path, 200))
		}
		for p := path.Dir(x.Path); p != "."; p = path.Dir(p) {
			if u.files[p] {
				return bad("unsent %q lies below a file in the archive", cut(x.Path, 200))
			}
		}
	}
	return nil
}

func (u *unpacker) entry(tr *tar.Reader, h *tar.Header, first bool) error {
	l := u.opt.Limits
	if h.Format == tar.FormatGNU {
		return bad("a GNU-format header")
	}
	for k := range h.PAXRecords {
		if k != "path" {
			return bad("a PAX record other than path (%q)", cut(k, 40))
		}
	}
	name := h.Name
	switch h.Typeflag {
	case tar.TypeReg, tar.TypeDir:
	default:
		return bad("an entry of type %q at %q: only regular files and directories", h.Typeflag, cut(name, 200))
	}
	if first {
		if name != ResultName || h.Typeflag != tar.TypeReg {
			return bad("the first entry must be %s", ResultName)
		}
		if h.Size > int64(l.ResultBytes) {
			return bad("%s is over %d bytes", ResultName, l.ResultBytes)
		}
		var r runnerapi.Result
		if err := runnerapi.DecodeStrict(tr, int64(l.ResultBytes), &r); err != nil {
			if u.d.err != nil || errors.Is(err, io.ErrUnexpectedEOF) {
				return incomplete("the body was cut off in result.json", err)
			}
			return bad("%s doesn't decode: %v", ResultName, cut(err.Error(), 200))
		}
		if err := r.Validate(); err != nil {
			return bad("%s: %v", ResultName, err)
		}
		if r.Files > l.Entries || r.Bytes > l.TreeBytes {
			return tooLarge("result.json declares %d files and %d bytes", r.Files, r.Bytes)
		}
		u.result = r
		return nil
	}
	if name == ResultName {
		return bad("a second %s", ResultName)
	}
	dir := h.Typeflag == tar.TypeDir
	rel := strings.TrimSuffix(name, "/")
	if rel == TreeDir {
		if !dir {
			return bad("a regular file named tree")
		}
		return nil
	}
	rel, ok := strings.CutPrefix(rel, TreeDir+"/")
	if !ok {
		return bad("an entry outside tree/: %q", cut(name, 200))
	}
	if !dir && strings.HasSuffix(name, "/") {
		return bad("a regular file whose name ends in /: %q", cut(name, 200))
	}
	if err := CheckPath(rel, l); err != nil {
		return bad("%q: %v", cut(name, 200), err)
	}
	u.entries++
	if u.entries > l.Entries {
		return tooLarge("more than %d entries", l.Entries)
	}
	if u.files[rel] || (u.dirs[rel] && !dir) {
		return bad("%q twice", cut(rel, 200))
	}
	for p := path.Dir(rel); p != "."; p = path.Dir(p) {
		if u.files[p] {
			return bad("%q lies under a file", cut(rel, 200))
		}
	}
	deep := Depth(rel) > l.Depth
	if dir {
		if u.dirs[rel] {
			return bad("%q twice", cut(rel, 200))
		}
		u.addDirs(rel)
		if deep {
			return nil // nothing to write; its files are refused one by one
		}
		return u.mkdirAll(rel)
	}
	u.files[rel] = true
	for p := path.Dir(rel); p != "."; p = path.Dir(p) {
		u.dirs[p] = true
	}
	u.nfiles++
	if u.nfiles > u.result.Files {
		return bad("more files than result.json's %d", u.result.Files)
	}
	// Stop at the header when the file can't fit what result.json said.
	if u.nbytes+h.Size > l.TreeBytes {
		return tooLarge("more than %d bytes of files", l.TreeBytes)
	}
	if u.nbytes+h.Size > u.result.Bytes {
		return bad("more bytes than result.json's %d", u.result.Bytes)
	}
	refuse := ""
	switch {
	case deep:
		refuse = fmt.Sprintf("more than %d directories deep", l.Depth)
	case h.Size > l.FileBytes:
		refuse = fmt.Sprintf("over %d MiB", l.FileBytes>>20)
	}
	if refuse != "" {
		n, err := io.Copy(io.Discard, tr)
		if err != nil {
			return u.readErr(err)
		}
		if err := u.count(n); err != nil {
			return err
		}
		u.refused = append(u.refused, Refused{Path: rel, Why: refuse})
		return nil
	}
	if d := path.Dir(rel); d != "." {
		if err := u.mkdirAll(d); err != nil {
			return err
		}
	}
	mode := os.FileMode(0o644)
	if h.Mode&0o100 != 0 {
		mode = 0o755
	}
	f, err := u.root.OpenFile(rel, os.O_WRONLY|os.O_CREATE|os.O_EXCL, mode)
	if err != nil {
		return err
	}
	n, err := io.Copy(f, tr)
	if err != nil {
		f.Close()
		var pe *os.PathError
		if errors.As(err, &pe) {
			return err // our write failed
		}
		return u.readErr(err)
	}
	if err := f.Chmod(mode); err != nil { // the umask doesn't decide
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	if err := u.count(n); err != nil {
		return err
	}
	u.written += n
	u.kept++
	return u.space()
}

func (u *unpacker) readErr(err error) error {
	if errors.Is(err, errDecodedCap) || errors.Is(err, errWireCap) {
		return tooLarge("the stream is over %d bytes", u.opt.Limits.StreamBytes)
	}
	return incomplete("the body was cut off in a file", err)
}

func (u *unpacker) count(n int64) error {
	u.nbytes += n
	if u.nbytes > u.opt.Limits.TreeBytes {
		return tooLarge("more than %d bytes of files", u.opt.Limits.TreeBytes)
	}
	if u.nbytes > u.result.Bytes {
		return bad("more bytes than result.json's %d", u.result.Bytes)
	}
	return nil
}

func (u *unpacker) space() error {
	if u.opt.Free == nil || u.written < u.nextChk {
		return nil
	}
	u.nextChk = u.written + checkEvery
	free, err := u.opt.Free()
	if err != nil {
		return err
	}
	if free < u.opt.MinFree {
		return &Error{Code: runnerapi.CodeNoSpace, Detail: "Cuttle's disk is nearly full"}
	}
	return nil
}

func (u *unpacker) addDirs(rel string) {
	for p := rel; p != "."; p = path.Dir(p) {
		u.dirs[p] = true
	}
}

func (u *unpacker) mkdirAll(rel string) error {
	if err := u.root.MkdirAll(rel, 0o700); err != nil {
		return err
	}
	for p := rel; p != "."; p = path.Dir(p) {
		u.madeDir = append(u.madeDir, p)
	}
	return nil
}

// sync fsyncs every directory made, then the tree's root.
func (u *unpacker) sync() error {
	seen := map[string]bool{}
	for _, d := range append(u.madeDir, ".") {
		if seen[d] {
			continue
		}
		seen[d] = true
		f, err := u.root.Open(d)
		if err != nil {
			return err
		}
		err = f.Sync()
		f.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

func cut(s string, n int) string { return runnerapi.CutText(s, n) }
