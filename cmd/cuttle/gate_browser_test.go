package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The command takes the pin and nothing else: a zip that isn't Google's is
// refused, and the home folder stays as it was.
func TestGateBrowserCommand(t *testing.T) {
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	os.Chmod(home, 0o755)
	t.Setenv("HOME", home)
	zip := filepath.Join(t.TempDir(), "b.zip")
	os.WriteFile(zip, []byte("not Google's"), 0o644)
	for _, c := range []struct {
		args []string
		want int
	}{{nil, 2}, {[]string{"remove"}, 2}, {[]string{"install", "now"}, 2}, {[]string{"install", "--url", "https://example.com/"}, 2},
		{[]string{"install", "--from", zip}, 1}, {[]string{"install", "--from", "/no/such.zip"}, 1}} {
		if got := runGateBrowser(c.args); got != c.want {
			t.Errorf("%v: exit %d, want %d", c.args, got, c.want)
		}
	}
	if ents, _ := os.ReadDir(home); len(ents) != 0 {
		t.Errorf("left behind: %v", ents)
	}
}
