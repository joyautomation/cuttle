package treetar

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

// ent is one entry of a test archive.
type ent struct {
	name string
	body string
	typ  byte
	mode int64
	link string
	pax  map[string]string
	gnu  bool
	size int64 // when set, the header's size (the body is written as is)
}

func file(name, body string) ent { return ent{name: name, body: body, typ: tar.TypeReg, mode: 0o644} }
func dir(name string) ent        { return ent{name: name, typ: tar.TypeDir, mode: 0o755} }

func result(files int, bytes int64, mod ...func(*runnerapi.Result)) ent {
	r := runnerapi.Result{Agent: "claude", AgentVersion: "2.1.346", Model: "claude-opus-5-5", Auth: runnerapi.AuthAPIKey,
		Files: files, Bytes: bytes, Unsent: []runnerapi.Unsent{}, Notes: []string{}}
	for _, m := range mod {
		m(&r)
	}
	b, _ := json.Marshal(r)
	return file(ResultName, string(b))
}

// archive writes es as a tar. end false leaves out the end-of-archive
// marker.
func archive(t *testing.T, end bool, es ...ent) []byte {
	t.Helper()
	var b bytes.Buffer
	w := tar.NewWriter(&b)
	for _, e := range es {
		h := &tar.Header{Name: e.name, Typeflag: e.typ, Mode: e.mode, Size: int64(len(e.body)), Linkname: e.link, PAXRecords: e.pax}
		if e.typ == tar.TypeDir || e.typ == tar.TypeSymlink || e.typ == tar.TypeLink {
			h.Size = 0
		}
		if e.size != 0 {
			h.Size = e.size
		}
		if e.gnu {
			h.Format = tar.FormatGNU
		} else if e.pax != nil {
			h.Format = tar.FormatPAX
		}
		if err := w.WriteHeader(h); err != nil {
			t.Fatalf("header %s: %v", e.name, err)
		}
		if h.Size > 0 {
			w.Write([]byte(e.body))
		}
	}
	if end {
		w.Close()
	} else {
		w.Flush()
	}
	return b.Bytes()
}

func small() runnerapi.Limits {
	l := runnerapi.DefaultLimits()
	l.FileBytes, l.Depth, l.Entries, l.TreeBytes = 16, 4, 20, 1000
	return l
}

func unpack(t *testing.T, body []byte, opt Options) (Unpacked, string, error) {
	t.Helper()
	if opt.Limits == (runnerapi.Limits{}) {
		opt.Limits = small()
	}
	dst := t.TempDir()
	u, err := Unpack(bytes.NewReader(body), dst, opt)
	return u, dst, err
}

func code(err error) string {
	var e *Error
	if errors.As(err, &e) {
		return e.Code
	}
	if err == nil {
		return "ok"
	}
	return "other: " + err.Error()
}

func good(t *testing.T) []byte {
	return archive(t, true,
		result(4, 3+4+20+1, func(r *runnerapi.Result) {
			r.Unsent = []runnerapi.Unsent{{Path: "units/a/link.st", Why: runnerapi.WhySymlink}}
		}),
		dir("tree/"), dir("tree/units/"),
		file("tree/units/a/main.st", "abc"),
		ent{name: "tree/units/a/run.sh", body: "#!/x", typ: tar.TypeReg, mode: 0o755},
		file("tree/big.bin", strings.Repeat("x", 20)),
		file("tree/a/b/c/d/e.st", "e"),
	)
}

func TestUnpackGood(t *testing.T) {
	body := good(t)
	u, dst, err := unpack(t, body, Options{})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if u.SHA256 != hex.EncodeToString(sum[:]) || u.Files != 4 || u.Bytes != 28 || u.Result.Agent != "claude" {
		t.Errorf("unpacked %+v", u)
	}
	want := []Refused{{"a/b/c/d/e.st", "more than 4 directories deep"}, {"big.bin", "over 0 MiB"}}
	if len(u.Refused) != 2 || u.Refused[0].Path != want[0].Path || u.Refused[1].Path != want[1].Path {
		t.Errorf("refused %+v", u.Refused)
	}
	for p, mode := range map[string]os.FileMode{"units/a/main.st": 0o644, "units/a/run.sh": 0o755, "units": os.ModeDir | 0o700, "units/a": os.ModeDir | 0o700} {
		fi, err := os.Lstat(filepath.Join(dst, p))
		if err != nil || fi.Mode() != mode {
			t.Errorf("%s: %v %v", p, fi.Mode(), err)
		}
	}
	for _, p := range []string{"big.bin", "a/b/c/d/e.st", ResultName, "tree"} {
		if _, err := os.Lstat(filepath.Join(dst, p)); err == nil {
			t.Errorf("%s was written", p)
		}
	}
	if b, _ := os.ReadFile(filepath.Join(dst, "units/a/main.st")); string(b) != "abc" {
		t.Errorf("main.st %q", b)
	}
}

// The SHA is of the wire bytes, gzip included, and the whole body is read
// (trailing bytes after the gzip stream too), so a retry of the same
// bytes hashes the same.
func TestUnpackGzipHash(t *testing.T) {
	var z bytes.Buffer
	zw := gzip.NewWriter(&z)
	zw.Write(good(t))
	zw.Close()
	body := append(z.Bytes(), "trailing"...)
	u, _, err := unpack(t, body, Options{Gzip: true})
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(body)
	if u.SHA256 != hex.EncodeToString(sum[:]) {
		t.Error("the hash isn't of the wire bytes")
	}
	// A gzip that doesn't check is the archive's fault.
	bad := append([]byte{}, z.Bytes()...)
	bad[len(bad)-6] ^= 0xff // the CRC
	if _, _, err := unpack(t, bad, Options{Gzip: true}); code(err) != runnerapi.CodeBadUpload {
		t.Errorf("bad crc: %v", err)
	}
	// A gzip cut off is incomplete.
	if _, _, err := unpack(t, z.Bytes()[:z.Len()/2], Options{Gzip: true}); code(err) != runnerapi.CodeIncomplete {
		t.Errorf("cut gzip: %v", err)
	}
}

// A body cut anywhere is incomplete, never a deletion and never a bad
// upload: at a block boundary Go's tar reader says io.EOF, so the end
// marker is checked.
func TestUnpackCutOff(t *testing.T) {
	full := good(t)
	unterminated := archive(t, false, result(1, 1), file("tree/a", "a"))
	for name, body := range map[string][]byte{
		"empty":           {},
		"no end marker":   unterminated,
		"one zero block":  append(append([]byte{}, unterminated...), make([]byte, 512)...),
		"mid header":      full[:700],
		"mid file":        full[:len(full)-1024-512-200],
		"at a block edge": full[:1536],
		"in the padding":  unterminated[:len(unterminated)-100],
		"in result.json":  full[:520],
	} {
		if _, _, err := unpack(t, body, Options{}); code(err) != runnerapi.CodeIncomplete {
			t.Errorf("%s: %v", name, err)
		}
	}
	// A body that fails on the wire is incomplete too.
	r := io.MultiReader(bytes.NewReader(full[:2000]), errReader{})
	if _, err := Unpack(r, t.TempDir(), Options{Limits: small()}); code(err) != runnerapi.CodeIncomplete {
		t.Errorf("wire error: %v", err)
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, errors.New("connection reset") }

func TestUnpackBad(t *testing.T) {
	r1 := result(1, 1)
	a := file("tree/a", "a")
	cases := map[string][]ent{
		"result not first":       {a, r1},
		"no result":              {dir("tree/"), a},
		"second result":          {r1, a, r1},
		"a file named tree":      {result(1, 1), file("tree", "a")},
		"another top-level name": {r1, a, file("other", "x")},
		"no file under tree":     {result(0, 0), dir("tree/")},
		"every file refused":     {result(2, 34), file("tree/big", strings.Repeat("b", 17)), file("tree/a/b/c/d/e", strings.Repeat("d", 17))},
		"a symlink":              {r1, a, {name: "tree/l", typ: tar.TypeSymlink, link: "/etc/passwd"}},
		"a hard link":            {r1, a, {name: "tree/h", typ: tar.TypeLink, link: "tree/a"}},
		"a fifo":                 {r1, a, {name: "tree/f", typ: tar.TypeFifo}},
		"a GNU header":           {r1, ent{name: "tree/a", body: "a", typ: tar.TypeReg, mode: 0o644, gnu: true}},
		"an xattr":               {r1, ent{name: "tree/a", body: "a", typ: tar.TypeReg, mode: 0o644, pax: map[string]string{"SCHILY.xattr.user.x": "y"}}},
		"a PAX comment":          {r1, ent{name: "tree/a", body: "a", typ: tar.TypeReg, mode: 0o644, pax: map[string]string{"comment": "y"}}},
		"..":                     {r1, file("tree/../a", "a")},
		".":                      {r1, file("tree/./a", "a")},
		"empty component":        {r1, file("tree//a", "a")},
		"absolute":               {r1, file("/tree/a", "a")},
		"twice":                  {result(2, 2), a, a},
		"file under a file":      {result(2, 2), a, file("tree/a/b", "b")},
		"a dir over a file":      {result(1, 1), a, dir("tree/a/")},
		"files mismatch":         {result(2, 1), a},
		"bytes mismatch":         {result(1, 2), a},
		"bytes over declared":    {result(1, 0), a},
		"result unknown field":   {file(ResultName, `{"agent":"claude","x":1}`), a},
		"result invalid":         {result(1, 1, func(r *runnerapi.Result) { r.Model = "a b" }), a},
		"unsent in the archive":  {result(1, 1, func(r *runnerapi.Result) { r.Unsent = []runnerapi.Unsent{{Path: "a", Why: "other"}} }), a},
		"unsent above a file":    {result(1, 1, func(r *runnerapi.Result) { r.Unsent = []runnerapi.Unsent{{Path: "d", Why: "other"}} }), file("tree/d/a", "a")},
		"unsent below a file":    {result(1, 1, func(r *runnerapi.Result) { r.Unsent = []runnerapi.Unsent{{Path: "a/x", Why: "other"}} }), a},
		"unsent bad path":        {result(1, 1, func(r *runnerapi.Result) { r.Unsent = []runnerapi.Unsent{{Path: "../x", Why: "other"}} }), a},
		"a long component":       {r1, file("tree/"+strings.Repeat("c", 256), "a")},
		"a long path":            {r1, file("tree/"+strings.Repeat("c/", 520)+"a", "a")},
	}
	for name, es := range cases {
		_, dst, err := unpack(t, archive(t, true, es...), Options{})
		if code(err) != runnerapi.CodeBadUpload {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var e *Error
		errors.As(err, &e)
		if !e.Terminal() || e.Detail == "" {
			t.Errorf("%s: %+v", name, e)
		}
		_ = dst
		if testing.Verbose() {
			t.Logf("%-24s %s", name, e.Detail)
		}
	}
	// A result that says the agent failed to run may come with no tree:
	// it is never ingested.
	failed := result(0, 0, func(r *runnerapi.Result) { r.Error = "claude exited with status 1" })
	for name, es := range map[string][]ent{"result alone": {failed}, "an empty tree dir": {failed, dir("tree/")}} {
		if u, _, err := unpack(t, archive(t, true, es...), Options{}); err != nil || u.Result.Error == "" {
			t.Errorf("an agent failure, %s: %+v %v", name, u, err)
		}
	}
	// An empty archive (only the end marker).
	if _, _, err := unpack(t, make([]byte, 1024), Options{}); code(err) != runnerapi.CodeBadUpload {
		t.Errorf("empty archive: %v", err)
	}
	// Garbage where a header goes.
	junk := append(archive(t, false, r1, a), bytes.Repeat([]byte{'z'}, 1024)...)
	if _, _, err := unpack(t, junk, Options{}); code(err) != runnerapi.CodeBadUpload {
		t.Errorf("junk header: %v", err)
	}
}

// A file under an unsent path's directory is fine: a symlink beside the
// files of its directory.
func TestUnsentBesideFiles(t *testing.T) {
	body := archive(t, true, result(1, 1, func(r *runnerapi.Result) {
		r.Unsent = []runnerapi.Unsent{{Path: "units/x/link.st", Why: runnerapi.WhySymlink}}
	}), file("tree/units/x/a.st", "a"))
	if _, _, err := unpack(t, body, Options{}); err != nil {
		t.Error(err)
	}
}

func TestUnpackTooLarge(t *testing.T) {
	var many []ent
	many = append(many, result(21, 21))
	for i := 0; i < 21; i++ {
		many = append(many, file("tree/f"+strings.Repeat("x", i), "a"))
	}
	l := small()
	cases := map[string]struct {
		body []byte
		l    runnerapi.Limits
	}{
		"entries":           {archive(t, true, many...), l},
		"declared bytes":    {archive(t, true, result(1, 5000), file("tree/a", "a")), l},
		"declared files":    {archive(t, true, result(500, 1), file("tree/a", "a")), l},
		"stream":            {good(t), func() runnerapi.Limits { x := l; x.StreamBytes = 2048; return x }()},
		"tree bytes header": {archive(t, true, result(1, 999), ent{name: "tree/a", body: strings.Repeat("a", 999), typ: tar.TypeReg, mode: 0o644}), func() runnerapi.Limits { x := l; x.TreeBytes = 500; x.FileBytes = 2000; return x }()},
	}
	for name, c := range cases {
		if _, _, err := unpack(t, c.body, Options{Limits: c.l}); code(err) != runnerapi.CodeTooLarge {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestUnpackNoSpace(t *testing.T) {
	free := func() (int64, error) { return 1 << 30, nil }
	if _, _, err := unpack(t, good(t), Options{Free: free, MinFree: 2 << 30}); code(err) != runnerapi.CodeNoSpace {
		t.Errorf("no space: %v", err)
	}
	if _, _, err := unpack(t, good(t), Options{Free: free, MinFree: 1 << 20}); err != nil {
		t.Errorf("space: %v", err)
	}
}

func TestCheckPath(t *testing.T) {
	l := runnerapi.DefaultLimits()
	for _, p := range []string{"a", "a/b.st", "units/x/.hidden", "a b/c", strings.Repeat("c", 255)} {
		if err := CheckPath(p, l); err != nil {
			t.Errorf("%q: %v", p, err)
		}
	}
	for _, p := range []string{"", "/a", "a//b", "./a", "a/..", "a/", "a\x00b", strings.Repeat("c", 256), strings.Repeat("a/", 600)} {
		if err := CheckPath(p, l); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	if Depth("a") != 1 || Depth("a/b/c") != 3 {
		t.Error("Depth")
	}
}

// one written file beside a refused one is a tree.
func TestUnpackSomeRefused(t *testing.T) {
	u, _, err := unpack(t, archive(t, true, result(2, 18), file("tree/a", "a"), file("tree/big", strings.Repeat("b", 17))), Options{})
	if err != nil || len(u.Refused) != 1 || u.Files != 2 {
		t.Fatalf("%+v %v", u, err)
	}
}

// a write that fails on a full disk is no_space (retried,
// the deadline moved), not a plain error the front answers with 500.
func TestNoSpace(t *testing.T) {
	for _, e := range []error{syscall.ENOSPC, syscall.EDQUOT} {
		err := noSpace(&os.PathError{Op: "write", Path: "x", Err: e})
		if code(err) != runnerapi.CodeNoSpace {
			t.Errorf("%v: %v", e, err)
		}
		var te *Error
		if errors.As(err, &te) && te.Terminal() {
			t.Errorf("%v: no_space is terminal", e)
		}
	}
	if err := noSpace(os.ErrPermission); code(err) == runnerapi.CodeNoSpace {
		t.Error("any write error became no_space")
	}
}
