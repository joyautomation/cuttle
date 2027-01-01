package olddata

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
)

func names(t *testing.T, dir string) (out []string) {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range ents {
		out = append(out, e.Name())
	}
	return out
}

func TestOldStateFolderIsRefusedAndLeftAlone(t *testing.T) {
	for _, f := range files {
		d := t.TempDir()
		if err := os.WriteFile(filepath.Join(d, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		for name, err := range map[string]error{"Look": Look(d), "Take": Take(d)} {
			if !errors.Is(err, ErrOld) || !strings.Contains(err.Error(), "Stop the old ") || strings.Contains(err.Error(), "STILL RUN") {
				t.Errorf("%s, %s: %v", name, f, err)
			}
		}
		if got := names(t, d); len(got) != 1 {
			t.Errorf("%s: the folder has %v", f, got)
		}
	}
}

func TestNewStateFolderIsMarkedAndStaysReefs(t *testing.T) {
	d := t.TempDir()
	if err := Look(filepath.Join(d, "none")); err != nil {
		t.Error("a folder that isn't there:", err)
	}
	if err := Take(d); err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		if err := os.WriteFile(filepath.Join(d, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(Look(d), Take(d)); err != nil {
		t.Error(err)
	}
}

// What the old serve left running would get a second controller beside it from a new folder, so the refusal names it.
func TestRefusalNamesWhatStillRuns(t *testing.T) {
	d := t.TempDir()
	if err := os.Mkdir(filepath.Join(d, "units"), 0o700); err != nil {
		t.Fatal(err)
	}
	lock := func(p string, how int) func() {
		f, err := os.OpenFile(filepath.Join(d, p), os.O_RDWR|os.O_CREATE, 0o600)
		if err == nil && how != 0 {
			err = unix.Flock(int(f.Fd()), how|unix.LOCK_NB)
		}
		if err != nil {
			t.Fatalf("%s: %v", p, err) // also when a look before this one still had it
		}
		return func() { f.Close() }
	}
	lock("units/rest.lock", 0)()
	serve, lift := lock("serve.lock", unix.LOCK_EX), lock("units/lift.lock", unix.LOCK_EX)
	const s, u = "ITS SERVE STILL RUNS. ", "UNITS OF IT STILL RUN: lift. "
	says := func(want, not string) {
		t.Helper()
		if err := Look(d); !errors.Is(err, ErrOld) || !strings.Contains(err.Error(), want+"Stop the old serve first") || not != "" && strings.Contains(err.Error(), not) {
			t.Errorf("want %q: %v", want, err)
		}
	}
	says(s+u, "rest")
	serve()
	says(u, s)
	lift()
	says("", "STILL RUN")
	lock("serve.lock", unix.LOCK_EX)() // the look kept none
	lock("units/lift.lock", unix.LOCK_EX)()
}

// A marker that is there is only looked at: a folder can be one that this login can't write.
func TestMarkerIsMadeOnce(t *testing.T) {
	d := t.TempDir()
	m := filepath.Join(d, Marker)
	then := time.Unix(1e9, 0)
	if err := errors.Join(Take(d), os.Chtimes(m, then, then), os.Chmod(m, 0o400), os.Chmod(d, 0o500)); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(d, 0o700)
	if err := Take(d); err != nil {
		t.Error(err)
	}
	if fi, err := os.Stat(m); err != nil || !fi.ModTime().Equal(then) || fi.Mode().Perm() != 0o400 {
		t.Errorf("the marker was touched: %v %v", fi, err)
	}
}

func TestMarkerThatIsNoFileIsRefused(t *testing.T) {
	for what, mk := range map[string]func(p string) error{
		"a folder":          func(p string) error { return os.Mkdir(p, 0o700) },
		"a link":            func(p string) error { return os.Symlink("/dev/null", p) },
		"a link to nothing": func(p string) error { return os.Symlink("none", p) },
	} {
		d := t.TempDir()
		if err := mk(filepath.Join(d, Marker)); err != nil {
			t.Fatal(err)
		}
		for _, err := range []error{Look(d), Take(d)} {
			if err == nil || errors.Is(err, ErrOld) || !strings.Contains(err.Error(), "is not a file but a link") {
				t.Errorf("%s: %v", what, err)
			}
		}
	}
}
