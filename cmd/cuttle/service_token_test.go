package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"
)

// add, list, revoke, and add again under the same name: the second add
// says the new token inherits the old one's requests.
func TestServiceTokenCLI(t *testing.T) {
	state, dir := t.TempDir(), t.TempDir()
	var o, e bytes.Buffer
	run := func(args ...string) int {
		o.Reset()
		e.Reset()
		return serviceToken(args, &o, &e)
	}
	if code := run("add", "--state", state, "--name", "reef", "--out", filepath.Join(dir, "a")); code != 0 || strings.Contains(o.String(), "inherits") {
		t.Fatalf("first add: %d %q %q", code, o.String(), e.String())
	}
	if code := run("add", "--state", state, "--name", "reef", "--out", filepath.Join(dir, "b")); code == 0 {
		t.Errorf("a second live token of one name was added")
	}
	if code := run("revoke", "--state", state, "--name", "reef"); code != 0 {
		t.Fatalf("revoke: %d %q", code, e.String())
	}
	if code := run("add", "--state", state, "--name", "reef", "--out", filepath.Join(dir, "c")); code != 0 || !strings.Contains(o.String(), "inherits the requests filed as service:reef") {
		t.Errorf("re-add: %d %q %q", code, o.String(), e.String())
	}
	if code := run("add", "--state", state, "--name", "other", "--out", filepath.Join(dir, "d")); code != 0 || strings.Contains(o.String(), "inherits") {
		t.Errorf("another name: %d %q", code, o.String())
	}
	if code := run("list", "--state", state); code != 0 || strings.Count(o.String(), "reef") != 2 {
		t.Errorf("list: %d %q", code, o.String())
	}
}
