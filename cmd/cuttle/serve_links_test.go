package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The file that serve looked at isn't run again to ask for its version. Another one is, once for each time that it changes.
func TestLinksFit(t *testing.T) {
	dir := t.TempDir()
	naut := func(name, version string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		script := "#!/bin/sh\necho x >>" + dir + "/asked\n" + version + "\n"
		if err := os.WriteFile(p+".new", []byte(script), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Rename(p+".new", p); err != nil { // another file, as an upgrade makes
			t.Fatal(err)
		}
		return p
	}
	asked := func() int {
		b, _ := os.ReadFile(dir + "/asked")
		os.Remove(dir + "/asked")
		return strings.Count(string(b), "x")
	}
	one, two := naut("one", "echo nautilus 99.0.0"), naut("two", "echo nautilus 0.1.0")
	fits := linksFit(one)
	for i, c := range []struct {
		path string
		want bool
		asks int
	}{{one, true, 0}, {one, true, 0}, {two, false, 1}, {two, false, 0}} {
		if got := fits(context.Background(), c.path); got != c.want {
			t.Errorf("%d: %v", i, got)
		}
		if n := asked(); n != c.asks {
			t.Errorf("%d: asked %d times, want %d", i, n, c.asks)
		}
	}
	naut("two", "exit 1")
	for range 2 { // no answer isn't kept
		if fits(context.Background(), two) || asked() != 1 {
			t.Error("a naut that says nothing")
		}
	}
	if fits(context.Background(), dir+"/none") {
		t.Error("one that isn't there")
	}
}
