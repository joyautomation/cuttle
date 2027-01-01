package links

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"time"
)

// A start after a crash goes into a folder that the unit could write to: what it put there isn't waited for.
func TestPutWaitsForNothing(t *testing.T) {
	t.Cleanup(func() { testHookLookedAt = func() {} })
	for _, writer := range []bool{false, true} { // without one the opening waits, with one the reading
		d := t.TempDir()
		p := filepath.Join(d, manifestName)
		if err := os.WriteFile(p, []byte("name: u\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		s, err := Take(d, "u")
		if err != nil {
			t.Fatal(err)
		}
		testHookLookedAt = func() {
			testHookLookedAt = func() {}
			if err := errors.Join(os.Remove(p), syscall.Mkfifo(p, 0o600)); err != nil {
				t.Error(err)
			}
			if writer {
				f, err := os.OpenFile(p, os.O_RDWR, 0)
				if err != nil {
					t.Error(err)
				}
				t.Cleanup(func() { f.Close() })
			}
		}
		done := make(chan error, 1)
		go func() { done <- s.Put("", nil) }()
		select {
		case err := <-done:
			if b, rerr := os.ReadFile(p); err != nil || rerr != nil || string(b) != "name: u\n" {
				t.Errorf("%s %v %v", b, err, rerr)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("it hangs, writer %v", writer)
		}
	}
}

func TestWriteNewLeavesWhatIsThere(t *testing.T) {
	d := t.TempDir()
	root, err := os.OpenRoot(d)
	if err != nil {
		t.Fatal(err)
	}
	defer root.Close()
	if err := errors.Join(os.WriteFile(filepath.Join(d, "other"), []byte("theirs"), 0o600), os.Link(filepath.Join(d, "other"), filepath.Join(d, "new"))); err != nil {
		t.Fatal(err)
	}
	if err := writeNew(root, "new", []byte("ours")); !errors.Is(err, fs.ErrExist) {
		t.Error(err)
	}
	if b, _ := os.ReadFile(filepath.Join(d, "other")); string(b) != "theirs" {
		t.Errorf("%s", b)
	}
}
