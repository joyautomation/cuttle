package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestServeBesideBoxServe(t *testing.T) {
	file, s := boxFiles(t, "127.0.0.1:8081")
	if x, err := besideBoxServe(file, "127.0.0.1:8081", true); err != nil || !x.Set() {
		t.Error(x.Set(), err)
	}
	if x, err := besideBoxServe("", "", false); err != nil || x.Set() {
		t.Error("without one:", x.Set(), err)
	}
	refused := func(word, addr string, signs bool) {
		t.Helper()
		if x, err := besideBoxServe(file, addr, signs); err == nil || x.Set() || !strings.Contains(err.Error(), word) {
			t.Errorf("%q: %v", word, err)
		}
	}
	refused("--signing-key", s.RunnerAddr, false)
	refused("as --runner-addr", "127.0.0.1:8082", true)
	refused("as --runner-addr", "", true)
	os.Chmod(s.Secret, 0o644)
	refused("the secret", s.RunnerAddr, true)
	os.Chmod(s.Secret, 0o600)
	os.Chmod(file, 0o666)
	refused("nobody else can write", s.RunnerAddr, true)
	os.Chmod(file, 0o644)
	t.Setenv("REEF_TEST_BOX_SERVE_OWNER", "")
	refused("root", s.RunnerAddr, true)
	t.Setenv("REEF_TEST_BOX_SERVE_OWNER", "0")
	refused("not root's", s.RunnerAddr, true)
}

func TestGitTokenCommand(t *testing.T) {
	file, s := boxFiles(t, "127.0.0.1:8081")
	out := filepath.Join(t.TempDir(), "token")
	run := func(want int, args ...string) string {
		t.Helper()
		var b bytes.Buffer
		if code := gitToken(append(args, "--box-serve", file), &b, &b); code != want {
			t.Errorf("%v: %d %s", args, code, b.String())
		}
		return b.String()
	}
	said := run(0, "add", "--name", "plc-2", "--out", out)
	token, err := os.ReadFile(out)
	if err != nil || strings.Contains(said, strings.TrimSpace(string(token))) {
		t.Errorf("%v, it printed %s", err, said)
	}
	if !strings.Contains(said, "--follow https://"+s.Listen+"/git/plc-2 --follow-pin '"+s.Pin+"'") {
		t.Errorf("it printed %s", said)
	}
	run(1, "add", "--name", "plc-2", "--out", out+"2")
	if _, err := os.Stat(out + "2"); err == nil {
		t.Error("a file was left")
	}
	run(0, "revoke", "--name", "plc-2")
	run(1, "revoke", "--name", "plc-2")
	if l := run(0, "list"); strings.Count(l, "plc-2") != 1 {
		t.Errorf("the list: %s", l)
	}
	run(2, "other")
	run(2, "add", "--name", "plc-2")

	var b bytes.Buffer
	if code := boxServe([]string{"pin", "--key", s.Key}, &b, &b); code != 0 || !strings.Contains(b.String(), s.Pin) {
		t.Errorf("pin: %d %s", code, b.String())
	}
	for _, args := range [][]string{nil, {"key"}, {"pin"}, {"--settings", file, "x"}} {
		if code := boxServe(args, &b, &b); code != 2 {
			t.Errorf("%v: %d", args, code)
		}
	}
}
