package main

import (
	"bytes"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/runnertoken"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The token goes to --out and nowhere else: not stdout, not stderr.
func TestRunnerTokenCLI(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "tok")
	var o, e bytes.Buffer
	if code := runnerToken([]string{"add", "--state", state, "--name", "dev-box", "--out", out}, &o, &e); code != 0 {
		t.Fatalf("add: %d %s", code, e.String())
	}
	tok, _ := os.ReadFile(out)
	if len(tok) < 50 || strings.Contains(o.String()+e.String(), strings.TrimSpace(string(tok))) {
		t.Errorf("the token was printed, or not written: %q", o.String())
	}
	o.Reset()
	if code := runnerToken([]string{"list", "--state", state}, &o, &e); code != 0 || !strings.Contains(o.String(), "dev-box") || !strings.Contains(o.String(), "api-key") {
		t.Errorf("list: %d %q", code, o.String())
	}
	if code := runnerToken([]string{"revoke", "--state", state, "--name", "dev-box"}, &o, &e); code != 0 {
		t.Errorf("revoke: %d %s", code, e.String())
	}
	if code := runnerToken([]string{"revoke", "--state", state, "--name", "dev-box"}, &o, &e); code != 1 {
		t.Errorf("revoke twice: %d", code)
	}
	if code := runnerToken([]string{"add", "--state", state, "--name", "x"}, &o, &e); code != 2 {
		t.Errorf("add without --out: %d", code)
	}
	if code := runnerToken([]string{"nope"}, &o, &e); code != 2 {
		t.Errorf("unknown: %d", code)
	}
}

// --scope and --owner: a pool token on a
// subscription and an owner Cuttle doesn't know are refused with no file
// left; list shows each token's scope and owner.
func TestRunnerTokenScopeCLI(t *testing.T) {
	state := t.TempDir()
	var o, e bytes.Buffer
	for _, args := range [][]string{
		{"--auth", "subscription", "--scope", "pool"},
		{"--auth", "api-key", "--scope", "team"},
		{"--owner", "bob"},
	} {
		out := filepath.Join(t.TempDir(), "tok")
		e.Reset()
		if code := runnerToken(append([]string{"add", "--state", state, "--name", "desk", "--out", out}, args...), &o, &e); code != 1 {
			t.Errorf("%v: exit %d %s", args, code, e.String())
		}
		if _, err := os.Lstat(out); err == nil {
			t.Errorf("%v: --out left behind", args)
		}
	}
	for _, c := range [][]string{
		{"pool-box", "--auth", "api-key", "--scope", "pool"},
		{"desk", "--auth", "subscription", "--owner", "admin"},
		{"old-box", "--auth", "api-key"},
	} {
		if code := runnerToken(append([]string{"add", "--state", state, "--name", c[0], "--out", filepath.Join(t.TempDir(), "t")}, c[1:]...), &o, &e); code != 0 {
			t.Fatalf("%v: %d %s", c, code, e.String())
		}
	}
	o.Reset()
	if code := runnerToken([]string{"list", "--state", state}, &o, &e); code != 0 {
		t.Fatal(e.String())
	}
	lines := map[string]string{}
	for _, l := range strings.Split(o.String(), "\n") {
		if f := strings.Fields(l); len(f) > 3 {
			lines[f[0]] = strings.Join(f[1:4], " ")
		}
	}
	for name, want := range map[string]string{"pool-box": "api-key pool admin", "desk": "subscription personal admin", "old-box": "api-key pool admin"} {
		if lines[name] != want {
			t.Errorf("list %s: %q, want %q\n%s", name, lines[name], want, o.String())
		}
	}
}

// serve's lookup passes the token's scope on: a personal API-key token
// that lost it would read as a pool token, and take anyone's requests.
func TestLookupKeepsScope(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "t")
	var o, e bytes.Buffer
	if code := runnerToken([]string{"add", "--state", state, "--name", "desk", "--auth", "api-key", "--scope", "personal", "--out", out}, &o, &e); code != 0 {
		t.Fatal(e.String())
	}
	tok, _ := os.ReadFile(out)
	c, err := lookup(runnertoken.OpenRegistry(state))(strings.TrimSpace(string(tok)))
	if err != nil || c.Scope != runnerapi.ScopePersonal || c.EffectiveScope() != runnerapi.ScopePersonal || c.Owner != "admin" {
		t.Errorf("caller %+v %v", c, err)
	}
}

// --label and the label command: labels reach serve's caller, a
// change needs no new token, and a label command without --set changes
// nothing rather than clearing them.
func TestRunnerTokenLabelsCLI(t *testing.T) {
	state := t.TempDir()
	out := filepath.Join(t.TempDir(), "t")
	run := func(want int, args ...string) string {
		t.Helper()
		var o, e bytes.Buffer
		if code := runnerToken(append([]string{args[0], "--state", state}, args[1:]...), &o, &e); code != want {
			t.Errorf("%v: exit %d, want %d: %s", args, code, want, e.String())
		}
		return o.String()
	}
	run(0, "add", "--name", "box", "--out", out, "--label", "strong-model", "--label", "in-plant")
	b, _ := os.ReadFile(out)
	reg := runnertoken.OpenRegistry(state)
	has := func(want string) {
		t.Helper()
		c, err := lookup(reg)(strings.TrimSpace(string(b)))
		if err != nil || strings.Join(c.Labels, ",") != want {
			t.Errorf("caller %+v %v, want labels %q", c, err, want)
		}
		if want == "" {
			want = "-"
		}
		if l := run(0, "list"); !strings.HasSuffix(strings.TrimSpace(l), " "+want) {
			t.Errorf("list, want %q last:\n%s", want, l)
		}
	}
	has("in-plant,strong-model")
	run(2, "label", "--name", "box") // no --set
	run(2, "label", "--set", "a")    // no --name
	run(2, "label", "--name", "box", "--label", "a")
	run(2, "revoke", "--name", "box", "--label", "a")
	run(2, "add", "--name", "x", "--out", out+"2", "--set", "a")
	run(1, "label", "--name", "box", "--set", "a,,b")
	run(1, "label", "--name", "nobody", "--set", "a")
	has("in-plant,strong-model")
	if o := run(0, "label", "--name", "box", "--set", "vendor-ide, in-plant,in-plant"); !strings.Contains(o, "before rolling serve back") ||
		!strings.Contains(o, "labels in-plant, vendor-ide, from its next take. Revoke the token to stop a round it holds now") {
		t.Errorf("says %q", o)
	}
	has("in-plant,vendor-ide")
	if o := run(0, "label", "--name", "box", "--set", ""); !strings.Contains(o, "no labels, from its next take. Revoke the token to stop a round it holds now") {
		t.Errorf("says %q", o)
	}
	has("")
}
