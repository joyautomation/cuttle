package instance

import (
	"os"
	"testing"
)

func TestLast(t *testing.T) {
	i := &Instance{StateDir: t.TempDir()}
	if got := i.Last(); got != "" {
		t.Errorf("missing: %q", got)
	}
	for _, c := range []string{"abc", "def"} {
		if err := i.saveLast(c); err != nil || i.Last() != c {
			t.Errorf("%s: %q %v", c, i.Last(), err)
		}
	}
	os.Remove(i.lastPath())
	if err := os.Mkdir(i.lastPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := i.Last(); got != "" {
		t.Errorf("unreadable: %q", got)
	}
}
