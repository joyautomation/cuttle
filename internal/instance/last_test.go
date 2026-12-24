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
	for range 2 { // also when there is nothing to forget
		if err := i.ForgetLast(); err != nil || i.Last() != "" {
			t.Errorf("forgotten: %q %v", i.Last(), err)
		}
	}
	if err := os.Mkdir(i.lastPath(), 0o700); err != nil {
		t.Fatal(err)
	}
	if got := i.Last(); got != "" {
		t.Errorf("unreadable: %q", got)
	}
	os.WriteFile(i.lastPath()+"/x", nil, 0o600)
	if err := i.ForgetLast(); err == nil {
		t.Error("it is still there, and nobody hears of it")
	}
}
