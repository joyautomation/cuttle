package treetar

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/runnerapi"
)

func write(t *testing.T, path, data string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), mode); err != nil {
		t.Fatal(err)
	}
}

type entry struct {
	name string
	mode int64
	data string
}

// readBack reads an archive the way the server's rules see it, failing on
// anything the packer must never write.
func readBack(t *testing.T, b []byte) []entry {
	t.Helper()
	tr := tar.NewReader(bytes.NewReader(b))
	var out []entry
	for {
		h, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		if h.Typeflag != tar.TypeReg {
			t.Errorf("%s: typeflag %q, want a regular file", h.Name, h.Typeflag)
		}
		if h.Format&tar.FormatGNU != 0 {
			t.Errorf("%s: GNU format", h.Name)
		}
		for k := range h.PAXRecords {
			if k != "path" {
				t.Errorf("%s: PAX record %q", h.Name, k)
			}
		}
		if h.Uid != 0 || h.Gid != 0 || h.Uname != "" || h.Gname != "" || !h.ModTime.IsZero() && h.ModTime.Unix() != 0 {
			t.Errorf("%s: owner or time in the header: %+v", h.Name, h)
		}
		data, err := io.ReadAll(tr)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, entry{h.Name, h.Mode, string(data)})
	}
	return out
}

func TestPackRules(t *testing.T) {
	dir := t.TempDir()
	outside := filepath.Join(t.TempDir(), "secret")
	write(t, outside, "the owner's secret", 0o600)

	write(t, filepath.Join(dir, "units/a/main.st"), "PROGRAM main END_PROGRAM\n", 0o644)
	write(t, filepath.Join(dir, "units/a/run.sh"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(dir, "QUESTIONS.md"), "why?\n", 0o644)
	write(t, filepath.Join(dir, "empty.txt"), "", 0o644)
	// Skipped: tool output and a built binary, neither sent nor unsent.
	write(t, filepath.Join(dir, "units/a/retain.json"), "{}", 0o644)
	write(t, filepath.Join(dir, "units/a/hmi/build/index.html"), "x", 0o644)
	write(t, filepath.Join(dir, "hmi/node_modules/x/index.js"), "x", 0o644)
	write(t, filepath.Join(dir, "units/a/bin/tool"), "\x7fELF\x02\x01rest", 0o755)
	// Unsent: links, special files.
	if err := os.Symlink(outside, filepath.Join(dir, "units/a/link.st")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Dir(outside), filepath.Join(dir, "dirlink")); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "hard1"), "h", 0o644)
	if err := os.Link(filepath.Join(dir, "hard1"), filepath.Join(dir, "units/hard2")); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(filepath.Join(dir, "fifo"), 0o644); err != nil {
		t.Fatal(err)
	}
	sock := filepath.Join(dir, "s.sock")
	l, err := net.Listen("unix", sock)
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	write(t, filepath.Join(dir, "locked/x.st"), "x", 0o644)
	if err := os.Chmod(filepath.Join(dir, "locked"), 0); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(filepath.Join(dir, "locked"), 0o755)

	p, err := Scan(dir, runnerapi.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	wantUnsent := []UnsentEntry{
		{"dirlink", WhySymlink}, {"fifo", WhyFIFO}, {"hard1", WhyHardlink}, {"s.sock", WhySocket},
		{"units/a/link.st", WhySymlink}, {"units/hard2", WhyHardlink},
	}
	if os.Geteuid() != 0 {
		wantUnsent = append(wantUnsent[:3], append([]UnsentEntry{{"locked", WhyUnreadable}}, wantUnsent[3:]...)...)
	}
	if !reflect.DeepEqual(p.Unsent, wantUnsent) {
		t.Errorf("unsent:\n got %v\nwant %v", p.Unsent, wantUnsent)
	}
	var buf bytes.Buffer
	if err := p.Write(&buf, []byte(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	got := readBack(t, buf.Bytes())
	want := []entry{
		{"result.json", 0o644, `{"x":1}`},
		{"tree/QUESTIONS.md", 0o644, "why?\n"},
		{"tree/empty.txt", 0o644, ""},
		{"tree/units/a/main.st", 0o644, "PROGRAM main END_PROGRAM\n"},
		{"tree/units/a/run.sh", 0o755, "#!/bin/sh\n"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("archive:\n got %v\nwant %v", got, want)
	}
	if p.Files != 4 || p.Bytes != int64(len("why?\n")+len("PROGRAM main END_PROGRAM\n")+len("#!/bin/sh\n")) {
		t.Errorf("totals: files %d bytes %d", p.Files, p.Bytes)
	}
	if strings.Contains(buf.String(), "the owner's secret") {
		t.Error("the symlink's target went into the archive")
	}
}

func TestPackLongAndUnicodeNames(t *testing.T) {
	dir := t.TempDir()
	// A long name that fits fits ustar's prefix or a PAX path record: either way only "path".
	long := strings.Repeat("d", 120) + "/" + strings.Repeat("f", 120) + ".st"
	write(t, filepath.Join(dir, long), "a", 0o644)
	write(t, filepath.Join(dir, "ünï/çødé.st"), "b", 0o644)
	// A path deeper than the archive allows: its longest fitting ancestor goes unsent.
	deep := ""
	for i := 0; i < 6; i++ {
		deep = filepath.Join(deep, strings.Repeat(string(rune('a'+i)), 200))
	}
	write(t, filepath.Join(dir, deep, "x.st"), "c", 0o644)
	// A file packed beside the deep path: its directory can't be unsent.
	write(t, filepath.Join(dir, "aaaa"+strings.Repeat("a", 196), "keep.st"), "k", 0o644)
	// Too deep under a dir that holds a packed file at every level: a note.
	lone := filepath.Join(strings.Repeat("z", 250), strings.Repeat("y", 250), strings.Repeat("x", 250), strings.Repeat("w", 250), strings.Repeat("v", 240))
	write(t, filepath.Join(dir, filepath.Dir(lone), "ok.st"), "o", 0o644)
	write(t, filepath.Join(dir, strings.Repeat("z", 250), "top.st"), "t", 0o644)
	write(t, filepath.Join(dir, strings.Repeat("z", 250), strings.Repeat("y", 250), "mid.st"), "m", 0o644)
	write(t, filepath.Join(dir, strings.Repeat("z", 250), strings.Repeat("y", 250), strings.Repeat("x", 250), "low.st"), "l", 0o644)
	write(t, filepath.Join(dir, lone), "v", 0o644)
	p, err := Scan(dir, runnerapi.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	if err := p.Write(&buf, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	got := readBack(t, buf.Bytes())
	names := []string{}
	for _, e := range got {
		names = append(names, e.name)
	}
	z, y, x := strings.Repeat("z", 250), strings.Repeat("y", 250), strings.Repeat("x", 250)
	want := []string{"result.json", "tree/" + strings.Repeat("a", 200) + "/keep.st", "tree/" + long,
		"tree/" + z + "/top.st", "tree/" + z + "/" + y + "/mid.st", "tree/" + z + "/" + y + "/" + x + "/low.st",
		"tree/" + z + "/" + y + "/" + x + "/" + strings.Repeat("w", 250) + "/ok.st", "tree/ünï/çødé.st"}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("names: got %q, want %q", names, want)
	}
	// 5 components of 200 and 4 slashes is 1004 bytes; a sixth passes
	// 1024. "aaa…" holds keep.st, which doesn't matter: the deepest wins.
	wantAt := strings.Join(strings.Split(deep, "/")[:5], "/")
	if !reflect.DeepEqual(p.Unsent, []UnsentEntry{{wantAt, WhyOther}}) {
		t.Errorf("unsent: got %v, want %s", p.Unsent, wantAt)
	}
	if len(p.Notes) != 1 || !strings.Contains(p.Notes[0], "too long") {
		t.Errorf("notes: %q", p.Notes)
	}
}

func TestPackRefusesAChangedTree(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.st"), "one", 0o644)
	p, err := Scan(dir, runnerapi.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	// Swapped for a symlink after the scan: Write must not follow it.
	os.Remove(filepath.Join(dir, "a.st"))
	outside := filepath.Join(t.TempDir(), "secret")
	write(t, outside, "sec", 0o600)
	os.Symlink(outside, filepath.Join(dir, "a.st"))
	if err := p.Write(io.Discard, []byte("{}")); !errors.Is(err, ErrChanged) {
		t.Fatalf("got %v, want ErrChanged", err)
	}
	// Grown after the scan.
	os.Remove(filepath.Join(dir, "a.st"))
	write(t, filepath.Join(dir, "a.st"), "one", 0o644)
	p, _ = Scan(dir, runnerapi.DefaultLimits())
	f, _ := os.OpenFile(filepath.Join(dir, "a.st"), os.O_APPEND|os.O_WRONLY, 0)
	f.WriteString("more")
	f.Close()
	if err := p.Write(io.Discard, []byte("{}")); !errors.Is(err, ErrChanged) {
		t.Fatalf("grown: got %v, want ErrChanged", err)
	}
}

// TestPackUnpackRoundTrip packs a tree with every awkward case the packer
// handles and checks that Unpack, Cuttle's end, takes the upload whole:
// the two ends share CheckPath, so nothing Pack sends breaks it.
func TestPackUnpackRoundTrip(t *testing.T) {
	src := t.TempDir()
	write(t, filepath.Join(src, "units/a.st"), "alpha", 0o644)
	write(t, filepath.Join(src, "bin/run.sh"), "#!/bin/sh\n", 0o755)
	write(t, filepath.Join(src, "ünï/çødé.st"), "uni", 0o644)
	write(t, filepath.Join(src, "empty.st"), "", 0o644)
	// Exactly PathMax bytes, relative to the tree: packed.
	edge := strings.Join([]string{strings.Repeat("a", 254), strings.Repeat("b", 255),
		strings.Repeat("c", 255), strings.Repeat("d", 255), "x"}, "/")
	if len(edge) != runnerapi.PathMax {
		t.Fatalf("edge is %d bytes", len(edge))
	}
	write(t, filepath.Join(src, edge), "edge", 0o644)
	// One byte over: unsent at an ancestor that holds no packed file.
	over := strings.Join([]string{"o", strings.Repeat("p", 255), strings.Repeat("q", 255),
		strings.Repeat("r", 255), strings.Repeat("s", 255)}, "/")
	if len(over) != runnerapi.PathMax+1 {
		t.Fatalf("over is %d bytes", len(over))
	}
	write(t, filepath.Join(src, over), "over", 0o644)
	// Deeper than Depth: packed (the path rules allow it); Cuttle refuses it.
	deep := strings.Repeat("d/", runnerapi.DepthMax) + "deep.st"
	write(t, filepath.Join(src, deep), "deep", 0o644)
	// A symlink beside packed files: unsent.
	if err := os.Symlink("/etc/passwd", filepath.Join(src, "units/link.st")); err != nil {
		t.Fatal(err)
	}

	p, err := Scan(src, runnerapi.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	wantUnsent := []UnsentEntry{{"o/" + strings.Repeat("p", 255) + "/" + strings.Repeat("q", 255) + "/" + strings.Repeat("r", 255), WhyOther},
		{"units/link.st", WhySymlink}}
	if !reflect.DeepEqual(p.Unsent, wantUnsent) {
		t.Fatalf("unsent: got %v, want %v", p.Unsent, wantUnsent)
	}
	rs := runnerapi.Result{Agent: "claude", AgentVersion: "2.1.346", Model: "claude-opus-5-5", Auth: runnerapi.AuthAPIKey,
		Files: int(p.Files), Bytes: p.Bytes, Unsent: []runnerapi.Unsent{}, Notes: p.Notes}
	for _, u := range p.Unsent {
		rs.Unsent = append(rs.Unsent, runnerapi.Unsent{Path: u.Path, Why: runnerapi.Why(u.Why)})
	}
	body, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := p.Write(zw, body); err != nil {
		t.Fatal(err)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	dst := t.TempDir() // Unpack takes a fresh, empty directory: the round's tree
	got, err := Unpack(&buf, dst, Options{Limits: runnerapi.DefaultLimits(), Gzip: true})
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if got.Files != int(p.Files) || got.Bytes != p.Bytes {
		t.Errorf("unpacked %d files, %d bytes; packed %d, %d", got.Files, got.Bytes, p.Files, p.Bytes)
	}
	if len(got.Refused) != 1 || got.Refused[0].Path != deep {
		t.Errorf("refused: %v, want only %s", got.Refused, deep)
	}
	if len(got.Result.Unsent) != len(wantUnsent) {
		t.Errorf("result unsent: %v", got.Result.Unsent)
	}
	for path, want := range map[string]string{"units/a.st": "alpha", "bin/run.sh": "#!/bin/sh\n",
		"ünï/çødé.st": "uni", "empty.st": "", edge: "edge"} {
		b, err := os.ReadFile(filepath.Join(dst, path))
		if err != nil || string(b) != want {
			t.Errorf("%.40s: got %q, %v; want %q", path, b, err, want)
		}
	}
	if st, err := os.Stat(filepath.Join(dst, "bin/run.sh")); err != nil || st.Mode()&0o100 == 0 {
		t.Errorf("run.sh lost its execute bit: %v %v", st, err)
	}
	for _, gone := range []string{"units/link.st", over, deep} {
		if _, err := os.Lstat(filepath.Join(dst, gone)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%.40s was written: %v", gone, err)
		}
	}
}

func TestOPath(t *testing.T) {
	if oPath != unix.O_PATH {
		t.Fatalf("oPath is %#x; O_PATH is %#x", oPath, unix.O_PATH)
	}
}

// TestWriteResultUnpacks: a result with error set goes alone (no tree/
// entry at all), and Unpack takes it with an empty tree.
func TestWriteResultUnpacks(t *testing.T) {
	rs := runnerapi.Result{Agent: "claude", AgentVersion: "2.1.346", Model: "claude-opus-5-5", Auth: runnerapi.AuthAPIKey,
		ExitCode: 1, Error: "the CLI failed", Unsent: []runnerapi.Unsent{}, Notes: []string{}}
	body, err := json.Marshal(rs)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := gzip.NewWriter(&buf)
	if err := WriteResult(zw, body); err != nil {
		t.Fatal(err)
	}
	zw.Close()
	dst := t.TempDir()
	got, err := Unpack(&buf, dst, Options{Limits: runnerapi.DefaultLimits(), Gzip: true})
	if err != nil {
		t.Fatalf("unpack: %v", err)
	}
	if got.Files != 0 || got.Result.Error != "the CLI failed" {
		t.Errorf("unpacked %+v", got)
	}
	if ents, _ := os.ReadDir(dst); len(ents) != 0 {
		t.Errorf("tree: %v", ents)
	}
}

// Subscription mode: LeaveOut moves every file holding the
// pattern into Unsent before anything is sent, a pattern split across
// io.Copy's 32 KiB reads included, and Write refuses a file that holds it
// by the time it is written.
func TestPackLeaveOut(t *testing.T) {
	dir := t.TempDir()
	pat := "sk-ant-oat01-"
	write(t, filepath.Join(dir, "units/a/key.st"), "x := '"+pat+"AAAA';\n", 0o644)
	split := strings.Repeat("a", 32<<10-5) + pat + "zz"
	write(t, filepath.Join(dir, "units/a/split.txt"), split, 0o644)
	write(t, filepath.Join(dir, "units/a/near.txt"), "sk-ant-oat01", 0o644) // one byte short
	write(t, filepath.Join(dir, "units/a/main.st"), "PROGRAM main END_PROGRAM\n", 0o644)
	p, err := Scan(dir, runnerapi.DefaultLimits())
	if err != nil {
		t.Fatal(err)
	}
	files, size := p.Files, p.Bytes
	if err := p.LeaveOut([]byte(pat), WhyKeyShaped); err != nil {
		t.Fatal(err)
	}
	want := []UnsentEntry{{"units/a/key.st", WhyKeyShaped}, {"units/a/split.txt", WhyKeyShaped}}
	if !reflect.DeepEqual(p.Unsent, want) {
		t.Errorf("unsent %+v, want %+v", p.Unsent, want)
	}
	if p.Files != files-2 || p.Bytes != size-int64(len(split))-int64(len("x := '"+pat+"AAAA';\n")) {
		t.Errorf("files %d bytes %d, from %d %d", p.Files, p.Bytes, files, size)
	}
	var buf bytes.Buffer
	if err := p.Write(&buf, []byte("{}")); err != nil {
		t.Fatal(err)
	}
	for _, e := range readBack(t, buf.Bytes()) {
		if strings.Contains(e.data, pat) {
			t.Errorf("%s was sent holding the pattern", e.name)
		}
	}
	// A file that holds it by the time it is written: same size, same
	// inode, so only the content check catches it.
	repl := pat + "PROGRAM mai\n"
	if len(repl) != len("PROGRAM main END_PROGRAM\n") {
		t.Fatal("the rewrite must keep the size")
	}
	write(t, filepath.Join(dir, "units/a/main.st"), repl, 0o644)
	if err := p.Write(io.Discard, []byte("{}")); !errors.Is(err, ErrChanged) {
		t.Errorf("a file that came to hold the pattern: got %v, want ErrChanged", err)
	}
}

// A path that holds the pattern refuses the whole pack: left out, its path
// would still go up in unsent.
func TestPackLeaveOutPath(t *testing.T) {
	pat := "sk-ant-oat01-"
	for name, mk := range map[string]func(dir string){
		"a file":      func(d string) { write(t, filepath.Join(d, "units/a/"+pat+"x.txt"), "x", 0o644) },
		"a directory": func(d string) { write(t, filepath.Join(d, "units/"+pat+"x/main.st"), "x", 0o644) },
		"a symlink": func(d string) {
			os.MkdirAll(filepath.Join(d, "u"), 0o755)
			os.Symlink("/etc/hostname", filepath.Join(d, "u", pat+"l"))
		},
	} {
		dir := t.TempDir()
		write(t, filepath.Join(dir, "units/a/main.st"), "PROGRAM main END_PROGRAM\n", 0o644)
		mk(dir)
		p, err := Scan(dir, runnerapi.DefaultLimits())
		if err != nil {
			t.Fatal(err)
		}
		if err := p.LeaveOut([]byte(pat), WhyKeyShaped); !errors.Is(err, ErrPathHolds) {
			t.Errorf("%s: %v", name, err)
		}
	}
}
