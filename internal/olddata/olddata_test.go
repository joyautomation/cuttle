package olddata

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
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
	for _, kind := range [][]string{Serve, Runner} {
		for _, f := range kind {
			d := t.TempDir()
			if err := os.WriteFile(filepath.Join(d, f), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if err := Look(d, kind); !errors.Is(err, ErrOld) {
				t.Errorf("Look, %s: %v", f, err)
			}
			if err := Take(d, kind); !errors.Is(err, ErrOld) {
				t.Errorf("Take, %s: %v", f, err)
			}
			if got := names(t, d); len(got) != 1 {
				t.Errorf("%s: the folder has %v", f, got)
			}
		}
	}
}

func TestNewStateFolderIsMarkedAndStaysReefs(t *testing.T) {
	d := t.TempDir()
	if err := Look(filepath.Join(d, "none"), Serve); err != nil {
		t.Error("a folder that isn't there:", err)
	}
	if err := Take(d, Serve); err != nil {
		t.Fatal(err)
	}
	for _, f := range append(append([]string{}, Serve...), Runner...) {
		if err := os.WriteFile(filepath.Join(d, f), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := errors.Join(Look(d, Serve), Take(d, Serve), Take(d, Runner)); err != nil {
		t.Error(err)
	}
}
