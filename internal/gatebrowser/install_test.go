package gatebrowser

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"hash/crc32"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/joyautomation/cuttle/internal/sandbox"
)

const top = "chrome-headless-shell-linux64/"

type entry struct {
	name string
	body string
	mode fs.FileMode
	says uint64 // the size its header claims, when it lies
}

func makeZip(t *testing.T, entries ...entry) []byte {
	t.Helper()
	var b bytes.Buffer
	w := zip.NewWriter(&b)
	for _, e := range entries {
		h := &zip.FileHeader{Name: e.name}
		if e.mode == 0 {
			e.mode = 0o644
		}
		h.SetMode(e.mode)
		var f io.Writer
		var err error
		if e.says != 0 {
			h.CRC32, h.CompressedSize64, h.UncompressedSize64 = crc32.ChecksumIEEE([]byte(e.body)), uint64(len(e.body)), e.says
			f, err = w.CreateRaw(h)
		} else {
			f, err = w.CreateHeader(h)
		}
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(f, e.body)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// good is a small zip like the real one, with modes that must not be kept.
var good = []entry{
	{name: top, mode: fs.ModeDir | 0o777},
	{name: top + "chrome-headless-shell", body: "the browser", mode: 0o600},
	{name: top + "libEGL.so", body: "a library", mode: 0o777 | fs.ModeSetuid},
	{name: top + "locales/en-US.pak", body: "words", mode: 0o666},
}

// with is the good zip and more.
func with(more ...entry) []entry { return append(slices.Clone(good), more...) }

func sum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

// home is an empty home folder that only this user can write to.
func home(t *testing.T) string {
	t.Helper()
	h, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(h, 0o755)
	t.Setenv("HOME", h)
	return h
}

// installer is one for the zip z, with room for little more than the good one.
func installer(t *testing.T, z []byte) *Installer {
	t.Helper()
	root, err := DefaultRoot()
	if err != nil {
		t.Fatal(err)
	}
	return &Installer{Platform: "linux64", Root: root, Limits: Limits{ZipBytes: 4096, Files: 6, FileBytes: 100, TotalBytes: 150},
		Pin: Pin{Version: "1.2.3.4", Platforms: map[string]Download{"linux64": {URL: "http://127.0.0.1:1/", SHA256: sum(z)}}}}
}

func zipFile(t *testing.T, z []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "browser.zip")
	if err := os.WriteFile(p, z, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// tree lists all under dir, with the modes.
func tree(t *testing.T, dir string) []string {
	t.Helper()
	var l []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		fi, err := d.Info()
		rel, _ := filepath.Rel(dir, p)
		l = append(l, fi.Mode().String()+" "+rel)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return l
}

func TestInstall(t *testing.T) {
	defer syscall.Umask(syscall.Umask(0)) // the modes don't rest on it
	h := home(t)
	z := makeZip(t, good...)
	in := installer(t, z)
	dir, err := in.Install(context.Background(), zipFile(t, z))
	if err != nil {
		t.Fatal(err)
	}
	if want := h + "/.local/share/cuttle/browser/1.2.3.4"; dir != want {
		t.Errorf("installed in %s, want %s", dir, want)
	}
	want := []string{
		"drwxr-xr-x .", "drwxr-xr-x .local", "drwxr-xr-x .local/share", "drwxr-xr-x .local/share/cuttle",
		"drwxr-xr-x .local/share/cuttle/browser", "drwxr-xr-x .local/share/cuttle/browser/1.2.3.4"}
	for _, f := range []string{"-rwxr-xr-x chrome-headless-shell", "-rw-r--r-- files.sha256", "-rwxr-xr-x launch", "-rw-r--r-- libEGL.so", "drwxr-xr-x locales", "-rw-r--r-- locales/en-US.pak"} {
		mode, name, _ := strings.Cut(f, " ")
		want = append(want, mode+" .local/share/cuttle/browser/1.2.3.4/"+name)
	}
	if got := tree(t, h); !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if b, _ := os.ReadFile(dir + "/launch"); string(b) != sandbox.BrowserLauncherText {
		t.Errorf("the launcher is %q", b)
	}
	if err := CheckFiles(dir, sum(z)); err != nil {
		t.Errorf("its own files: %v", err)
	}

	// Once more: nothing to do, so the zip isn't looked at.
	if _, err := in.Install(context.Background(), "/no/such.zip"); err != nil {
		t.Errorf("again: %v", err)
	}
	// A folder with a fault is replaced, and what a killed install left goes.
	os.WriteFile(dir+"/libEGL.so", []byte("changed!!"), 0o644)
	os.MkdirAll(in.Root+"/.new-1/x", 0o755)
	os.MkdirAll(in.Root+"/.old-1/x", 0o755)
	os.MkdirAll(in.Root+"/1.2.3.3", 0o755) // another version stays
	if _, err := in.Install(context.Background(), zipFile(t, z)); err != nil {
		t.Fatalf("over a changed one: %v", err)
	}
	if err := CheckFiles(dir, sum(z)); err != nil {
		t.Errorf("not replaced: %v", err)
	}
	if ents, _ := os.ReadDir(in.Root); len(ents) != 2 || ents[0].Name() != "1.2.3.3" {
		t.Errorf("left in %s: %v", in.Root, ents)
	}
}

// Each of these zips has the hash that is asked for, so what refuses it is the
// rule named, and nothing is left behind.
func TestInstallRefusesTheZip(t *testing.T) {
	big := strings.Repeat("x", 101)
	many := with(entry{name: top + "a"}, entry{name: top + "b"}, entry{name: top + "c"})
	for _, c := range []struct {
		what, why string
		zip       []entry
	}{
		{"a link", "neither a file nor a folder", with(entry{name: top + "l", body: "/etc/passwd", mode: fs.ModeSymlink | 0o777})},
		{"a link named as a folder", "neither a file nor a folder", with(entry{name: top + "l/", mode: fs.ModeSymlink | 0o777})},
		{"a device", "neither a file nor a folder", with(entry{name: top + "d", mode: fs.ModeDevice | 0o666})},
		{"a character device", "neither a file nor a folder", with(entry{name: top + "d", mode: fs.ModeDevice | fs.ModeCharDevice | 0o666})},
		{"a pipe", "neither a file nor a folder", with(entry{name: top + "p", mode: fs.ModeNamedPipe | 0o666})},
		{"a socket", "neither a file nor a folder", with(entry{name: top + "s", mode: fs.ModeSocket | 0o666})},
		{"a folder named as a file", "neither a file nor a folder", with(entry{name: top + "f", mode: fs.ModeDir | 0o755})},
		{"a path out of the folder", "not a plain path", with(entry{name: top + "../../x"})},
		{"a path out and back", "not a plain path", with(entry{name: top + "a/../b"})},
		{"a full path", "not a plain path", with(entry{name: "/tmp/x"})},
		{"a full path in the folder", "not a plain path", with(entry{name: top + "/tmp/x"})},
		{"a path beside the folder", "not a plain path", with(entry{name: "other/x"})},
		{"a backslash", "not a plain path", with(entry{name: top + `..\x`})},
		{"a line break", "not a plain path", with(entry{name: top + "a\nb"})},
		{"the same file twice", "twice", with(entry{name: top + "libEGL.so"})},
		{"a launcher of its own", "which Cuttle writes itself", with(entry{name: top + "launch"})},
		{"a list of its own", "which Cuttle writes itself", with(entry{name: top + "files.sha256"})},
		{"too many files", "more than 6 files", many},
		{"too large a file", "larger than 100 bytes", with(entry{name: top + "x", body: big})},
		{"too much together", "larger than 150 bytes together", with(entry{name: top + "x", body: big[:90]}, entry{name: top + "y", body: big[:90]})},
		{"a file larger than it says", "x: zip: not a valid zip file", with(entry{name: top + "x", body: big, says: 5})},
		{"a file smaller than it says", "x: unexpected EOF", with(entry{name: top + "x", body: "abc", says: 50})},
		{"a file under a file", "not a directory", with(entry{name: top + "libEGL.so/x", body: "x"})},
		{"no browser", "has no chrome-headless-shell", good[2:]},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := home(t)
			before := tree(t, h)
			z := makeZip(t, c.zip...)
			_, err := installer(t, z).Install(context.Background(), zipFile(t, z))
			if err == nil || !strings.Contains(err.Error(), c.why) {
				t.Errorf("want %q: %v", c.why, err)
			}
			if after := tree(t, h); !slices.Equal(before, after) {
				t.Errorf("left behind: %v", after)
			}
		})
	}
}

// os.Root is the second wall: what judge let through by mistake stays in the
// folder all the same.
func TestUnpackStaysInItsFolder(t *testing.T) {
	outer := t.TempDir()
	os.Mkdir(outer+"/in", 0o755)
	os.Symlink(outer, outer+"/in/out")
	z := makeZip(t, with(entry{name: top + "out/x", body: "x"})...)
	if err := unpack(context.Background(), bytes.NewReader(z), int64(len(z)), outer+"/in", strings.TrimSuffix(top, "/"), sum(z), defaultLimits); err == nil {
		t.Error("it followed a link")
	}
	if _, err := os.Lstat(outer + "/x"); err == nil {
		t.Error("it wrote beside its folder")
	}
}

// Refusals before the zip is unpacked, or even asked for.
func TestInstallRefusesFirst(t *testing.T) {
	z := makeZip(t, good...)
	var asked atomic.Int32
	answer := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.URL.Path {
		case "/moved":
			http.Redirect(w, r, "/zip", http.StatusFound)
		case "/zip":
			w.Write(z)
		default:
			http.NotFound(w, r)
		}
	})
	srv := httptest.NewServer(answer)
	defer srv.Close()
	pipe := filepath.Join(t.TempDir(), "pipe")
	if err := unix.Mkfifo(pipe, 0o644); err != nil {
		t.Fatal(err)
	}
	set := func(url, sum string) func(*Installer) {
		return func(in *Installer) { in.Pin.Platforms["linux64"] = Download{URL: srv.URL + url, SHA256: sum} }
	}
	for _, c := range []struct {
		what, why string
		change    func(*Installer)
		from      string
		asked     int32
	}{
		{"no hash", "doesn't have the checksum", set("/zip", ""), "", 0},
		{"no hash, with --from", "doesn't have the checksum", set("/zip", ""), zipFile(t, z), 0},
		{"another platform", "no browser for this kind of machine", func(in *Installer) { in.Platform = "" }, "", 0},
		{"a wrong hash", "nothing was unpacked", set("/zip", sum([]byte("x"))), "", 1},
		{"a wrong hash with --from", "nothing was unpacked", set("/zip", sum([]byte("x"))), zipFile(t, z), 0},
		{"a zip that is too large", "larger than 50 bytes", func(in *Installer) { set("/zip", sum(z))(in); in.Limits.ZipBytes = 50 }, "", 1},
		{"a redirect", "302", set("/moved", sum(z)), "", 1},
		{"no such address", "404", set("/gone", sum(z)), "", 1},
		{"no such file", "no such file", nil, "/no/such.zip", 0},
		{"a pipe", "is not a file", nil, pipe, 0},
		{"a folder", "is not a file", nil, t.TempDir(), 0},
	} {
		t.Run(c.what, func(t *testing.T) {
			h := home(t)
			before := tree(t, h)
			in := installer(t, z)
			if c.change != nil {
				c.change(in)
			}
			asked.Store(0)
			_, err := in.Install(context.Background(), c.from)
			if err == nil || !strings.Contains(err.Error(), c.why) {
				t.Errorf("want %q: %v", c.why, err)
			}
			if after := tree(t, h); !slices.Equal(before, after) {
				t.Errorf("left behind: %v", after)
			}
			if n := asked.Load(); n != c.asked {
				t.Errorf("%d requests, want %d", n, c.asked)
			}
		})
	}
	// The control: the same server, and the right hash.
	home(t)
	in := installer(t, z)
	set("/zip", sum(z))(in)
	if _, err := in.Install(context.Background(), ""); err != nil {
		t.Errorf("a download with the right hash: %v", err)
	}
}

// Every folder at fault is named before anything is fetched, and stays as it is.
func TestInstallWantsFoldersOfItsOwn(t *testing.T) {
	h := home(t)
	os.MkdirAll(h+"/.local/share", 0o755)
	os.Chmod(h+"/.local", 0o775)
	os.Chmod(h+"/.local/share", 0o775)
	before := tree(t, h)
	z := makeZip(t, good...)
	in := installer(t, z)
	in.Client = &http.Client{Transport: roundTrip(func(*http.Request) (*http.Response, error) {
		t.Error("it went to fetch the zip")
		return nil, errors.New("no")
	})}
	_, err := in.Install(context.Background(), "")
	if want := "chmod go-w " + h + "/.local/share " + h + "/.local"; err == nil || !strings.HasSuffix(err.Error(), want) {
		t.Errorf("want %q: %v", want, err)
	}
	if after := tree(t, h); !slices.Equal(before, after) {
		t.Errorf("changed: %v", after)
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestInstallOneAtATime(t *testing.T) {
	home(t)
	z := makeZip(t, good...)
	in := installer(t, z)
	undo, err := makeDirs(in.Root)
	if err != nil {
		t.Fatal(err)
	}
	defer undo()
	other, err := os.Open(in.Root)
	if err != nil {
		t.Fatal(err)
	}
	// Shared, so this also holds that the install wants the lock for itself.
	if err := unix.Flock(int(other.Fd()), unix.LOCK_SH); err != nil {
		t.Fatal(err)
	}
	if _, err := in.Install(context.Background(), zipFile(t, z)); err == nil || !strings.Contains(err.Error(), "another install") {
		t.Errorf("beside another: %v", err)
	}
	other.Close()
	if _, err := in.Install(context.Background(), zipFile(t, z)); err != nil {
		t.Errorf("after the other: %v", err)
	}
}

// Several first installs at once: none trips over a folder that another one has
// just made, or takes one away that another one works in.
func TestFirstInstallsAtOnce(t *testing.T) {
	z := makeZip(t, good...)
	from := zipFile(t, z)
	for range 200 {
		home(t)
		in := installer(t, z)
		start, errs := make(chan struct{}), make(chan error)
		for range 4 {
			go func() {
				<-start
				_, err := in.Install(context.Background(), from)
				errs <- err
			}()
		}
		close(start)
		done := 0
		for range 4 {
			if err := <-errs; err == nil {
				done++
			} else if !strings.Contains(err.Error(), "another install is running") {
				t.Fatal(err)
			}
		}
		if done == 0 {
			t.Fatal("none of them installed it")
		}
	}
}

// What is unpacked is the copy that was hashed, also when the file it came from
// changes right after.
func TestFetchKeepsItsCopy(t *testing.T) {
	z := makeZip(t, good...)
	from := zipFile(t, z)
	in := installer(t, z)
	f, size, err := in.fetch(context.Background(), in.Pin.Platforms["linux64"], from, t.TempDir(), 4096)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	changed := bytes.Repeat([]byte("x"), len(z))
	if err := os.WriteFile(from, changed, 0o644); err != nil { // the same file, not a new one
		t.Fatal(err)
	}
	if got, err := io.ReadAll(io.NewSectionReader(f, 0, size)); err != nil || !bytes.Equal(got, z) {
		t.Errorf("the copy changed with its source (%v)", err)
	}

	// The same for the whole install: the file changes between the hash and the unpacking.
	home(t)
	os.WriteFile(from, z, 0o644)
	in = installer(t, z)
	in.Logf = func(f string, _ ...any) {
		if f == "unpacking" {
			os.WriteFile(from, changed, 0o644)
		}
	}
	dir, err := in.Install(context.Background(), from)
	if err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(from); !bytes.Equal(b, changed) {
		t.Error("the file didn't change, so this shows nothing")
	}
	if err := CheckFiles(dir, sum(z)); err != nil {
		t.Error(err)
	}
}

func TestDefaultRoot(t *testing.T) {
	h := home(t)
	if root, err := DefaultRoot(); err != nil || root != h+"/.local/share/cuttle/browser" {
		t.Errorf("%q %v", root, err)
	}
	t.Chdir(h)
	for _, rel := range []string{".", "x/.."} {
		t.Setenv("HOME", rel)
		if root, err := DefaultRoot(); err == nil || !strings.Contains(err.Error(), "not a full path") {
			t.Errorf("HOME=%s: %q %v", rel, root, err)
		}
	}
}

func TestCheckFiles(t *testing.T) {
	home(t)
	z := makeZip(t, good...)
	in := installer(t, z)
	if err := CheckFiles(in.Root+"/1.2.3.4", sum(z)); !errors.Is(err, ErrNotInstalled) {
		t.Errorf("before the install: %v", err)
	}
	for _, c := range []struct {
		what, why string
		change    func(dir string)
	}{
		{"a changed file", "libEGL.so has changed", func(d string) { os.WriteFile(d+"/libEGL.so", []byte("b library"), 0o644) }},
		{"a changed launcher", "launch has changed", func(d string) { os.WriteFile(d+"/launch", []byte("#!/bin/sh\n"), 0o755) }},
		{"a missing file", "en-US.pak is missing", func(d string) { os.Remove(d + "/locales/en-US.pak") }},
		{"one file more", "doesn't belong there", func(d string) { os.WriteFile(d+"/locales/x", nil, 0o644) }},
		{"a link to the same bytes", "doesn't belong there", func(d string) {
			os.Rename(d+"/libEGL.so", d+"/../lib")
			os.Symlink("../lib", d+"/libEGL.so")
		}},
		{"no list", "files.sha256", func(d string) { os.Remove(d + "/files.sha256") }},
		{"a list with a line that isn't one", "isn't a hash and a name", func(d string) {
			f, _ := os.OpenFile(d+"/files.sha256", os.O_APPEND|os.O_WRONLY, 0)
			f.WriteString("abc\n")
			f.Close()
		}},
		{"an empty list", "from another download", func(d string) { os.WriteFile(d+"/files.sha256", nil, 0o644) }},
	} {
		dir, err := in.Install(context.Background(), zipFile(t, z))
		if err != nil {
			t.Fatal(err)
		}
		c.change(dir)
		if err := CheckFiles(dir, sum(z)); err == nil || !strings.Contains(err.Error(), c.why) {
			t.Errorf("%s: want %q: %v", c.what, c.why, err)
		}
	}
	dir, err := in.Install(context.Background(), zipFile(t, z))
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range []string{"", sum([]byte("x"))} {
		if CheckFiles(dir, s) == nil {
			t.Errorf("files of another zip passed for %q", s)
		}
	}
}

func TestPin(t *testing.T) {
	p, err := Pinned()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"linux64", "linux-arm64"} {
		want := "https://storage.googleapis.com/chrome-for-testing-public/" + p.Version + "/" + name + "/chrome-headless-shell-" + name + ".zip"
		if p.Platforms[name].URL != want {
			t.Errorf("%s: %q, want %q", name, p.Platforms[name].URL, want)
		}
	}
	if len(p.Platforms) != 2 || p.Released.Year() < 2026 {
		t.Errorf("%+v", p)
	}
	ok := string(pinFile)
	for _, c := range [][2]string{{`"159.`, `"../159.`}, {`"released": "2026-12-17",`, ``}, {`"released"`, `"date"`}, {`"platforms"`, `"more": 1, "platforms"`}, {`"linux64": {`, `"linux64": {"size": 1, `}, {`2026-`, `26-`}, {`https:`, `http:`}, {`"sha256": "`, `"sha256": "x`}} {
		if _, err := parsePin([]byte(strings.Replace(ok, c[0], c[1], 1))); err == nil {
			t.Errorf("a pin with %s for %s passed", c[1], c[0])
		}
	}
}
