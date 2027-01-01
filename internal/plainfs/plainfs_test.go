package plainfs

import (
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"testing/fstest"
)

func open(t *testing.T) (*FS, string) {
	t.Helper()
	root := t.TempDir()
	must(t, os.MkdirAll(filepath.Join(root, "a", "b"), 0o755))
	must(t, os.WriteFile(filepath.Join(root, "a", "b", "f"), []byte("text"), 0o644))
	must(t, os.WriteFile(filepath.Join(root, "a", "run"), nil, 0o755))
	must(t, os.Mkdir(filepath.Join(root, "empty"), 0o755))
	f, err := Open(root)
	must(t, err)
	t.Cleanup(func() { f.Close() })
	return f, root
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestItIsAnFS(t *testing.T) {
	f, _ := open(t)
	if err := fstest.TestFS(f, "a/b/f", "a/run", "empty"); err != nil {
		t.Error(err)
	}
}

// What it can't open it says as os.DirFS does, with the name below the root.
func TestErrorsAreThoseOfDirFS(t *testing.T) {
	f, root := open(t)
	for _, name := range []string{"nope", "a/nope", "nope/x", "a/b/f/x"} {
		_, err := fs.ReadFile(f, name)
		_, want := fs.ReadFile(os.DirFS(root), name)
		if err == nil || err.Error() != want.Error() {
			t.Errorf("%q: %v, want %v", name, err, want)
		}
	}
	for _, name := range []string{"../x", "/x", "", "a//b", "a/../a", "a\x00b"} {
		if _, err := f.ReadFile(name); !errors.Is(err, fs.ErrInvalid) {
			t.Errorf("%q: %v", name, err)
		}
	}
}

func TestNoLinkIsFollowed(t *testing.T) {
	f, root := open(t)
	must(t, os.Symlink("b/f", filepath.Join(root, "a", "file")))
	must(t, os.Symlink("b", filepath.Join(root, "a", "dir")))
	must(t, os.Symlink("nowhere", filepath.Join(root, "a", "broken")))
	for _, name := range []string{"a/file", "a/dir", "a/dir/f", "a/broken"} {
		if _, err := f.ReadFile(name); !errors.Is(err, ErrLink) {
			t.Errorf("read %s: %v", name, err)
		}
		if _, err := f.Stat(name); !errors.Is(err, ErrLink) {
			t.Errorf("stat %s: %v", name, err)
		}
	}
	if _, err := f.ReadDir("a/dir"); !errors.Is(err, ErrLink) {
		t.Errorf("list a/dir: %v", err)
	}
	es, err := f.ReadDir("a")
	must(t, err)
	kinds := map[string]fs.FileMode{}
	for _, e := range es {
		kinds[e.Name()] = e.Type()
	}
	if kinds["dir"] != fs.ModeSymlink || kinds["file"] != fs.ModeSymlink || kinds["b"] != fs.ModeDir || kinds["run"] != 0 {
		t.Errorf("%v", kinds)
	}
}

func TestPipesAndSocketsAreNotOpened(t *testing.T) {
	f, root := open(t)
	must(t, syscall.Mkfifo(filepath.Join(root, "pipe"), 0o644))
	fd, err := syscall.Socket(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	must(t, err)
	defer syscall.Close(fd)
	here, err := os.Getwd()
	must(t, err)
	must(t, os.Chdir(root)) // a socket's path is short
	defer os.Chdir(here)
	must(t, syscall.Bind(fd, &syscall.SockaddrUnix{Name: "sock"}))
	for _, name := range []string{"pipe", "sock"} {
		if _, err := f.ReadFile(name); !errors.Is(err, ErrNotRegular) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

// Another entry in the place of the one looked at is refused too: what counts is what was opened.
func TestAnEntrySwappedAfterTheLook(t *testing.T) {
	for want, put := range map[error]func(p string) error{
		ErrLink:        func(p string) error { return os.Symlink("/etc/passwd", p) },
		ErrNotRegular:  func(p string) error { return syscall.Mkfifo(p, 0o644) },
		ErrTooLarge:    func(p string) error { return sized(p, MaxFile+1) },
		fs.ErrNotExist: func(string) error { return nil },
	} {
		f, root := open(t)
		p := filepath.Join(root, "a", "b", "f")
		f.lookedAt = func(string) { must(t, os.Remove(p)); must(t, put(p)) }
		if _, err := f.ReadFile("a/b/f"); !errors.Is(err, want) {
			t.Errorf("%v, want %v", err, want)
		}
	}
}

func sized(p string, n int64) error {
	if err := os.WriteFile(p, nil, 0o644); err != nil {
		return err
	}
	return os.Truncate(p, n)
}

func TestAFileHasALimit(t *testing.T) {
	f, root := open(t)
	p := filepath.Join(root, "big")
	must(t, sized(p, MaxFile))
	if b, err := f.ReadFile("big"); err != nil || len(b) != MaxFile {
		t.Errorf("the largest: %d bytes, %v", len(b), err)
	}
	o, err := f.Open("big")
	must(t, err)
	defer o.Close()
	must(t, sized(p, MaxFile+1))
	if _, err := f.ReadFile("big"); !errors.Is(err, ErrTooLarge) {
		t.Errorf("one byte more: %v", err)
	}
	// It grew while it was open.
	if n, err := io.Copy(io.Discard, o); !errors.Is(err, ErrTooLarge) || n > MaxFile {
		t.Errorf("grown: %d bytes, %v", n, err)
	}
}

func TestTheRootMayBeALink(t *testing.T) {
	_, root := open(t)
	link := filepath.Join(t.TempDir(), "link")
	must(t, os.Symlink(root, link))
	f, err := Open(link)
	must(t, err)
	defer f.Close()
	if b, err := f.ReadFile("a/b/f"); err != nil || string(b) != "text" {
		t.Errorf("%q %v", b, err)
	}
	if _, err := Open(filepath.Join(root, "a", "run")); err == nil {
		t.Error("a file is no root")
	}
}
