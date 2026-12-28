package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/joyautomation/cuttle/internal/goahead"
	"github.com/joyautomation/cuttle/internal/sandbox"
)

func TestBuilderKeyCommand(t *testing.T) {
	dir := t.TempDir()
	run := func(args ...string) (int, string) {
		var out bytes.Buffer
		code := builderKey(args, &out, &out)
		return code, out.String()
	}
	a, b := filepath.Join(dir, "a.key"), filepath.Join(dir, "b.key")
	if code, out := run("new", "--name", "a", "--out", a); code != 0 {
		t.Fatal(out)
	}
	if code, out := run("new", "--name", "b", "--out", b, "--system-from", a+".pub"); code != 0 {
		t.Fatal(out)
	}
	field := func(out, name string) string {
		_, v, _ := strings.Cut(out, name)
		v, _, _ = strings.Cut(v, "\n")
		return strings.TrimSpace(v)
	}
	_, sa := run("show", a)
	_, pa := run("show", a+".pub")
	_, sb := run("show", b)
	if field(sa, "key id:") == "" || field(sa, "key id:") != field(pa, "key id:") || field(sa, "key id:") == field(sb, "key id:") {
		t.Errorf("key ids:\n%s%s%s", sa, pa, sb)
	}
	if field(sa, "system:") == "" || field(sa, "system:") != field(sb, "system:") {
		t.Errorf("systems:\n%s%s", sa, sb)
	}
	for _, bad := range [][]string{
		nil, {"x"}, {"new"}, {"new", "--name", "a"}, {"show"}, {"show", filepath.Join(dir, "none")},
		{"new", "--name", "a", "--out", a}, {"new", "--name", "a", "--out", filepath.Join(dir, "c"), "--system-from", a + ".pub"},
		{"new", "--name", "c", "--out", filepath.Join(dir, "c"), "--system-from", a}, {"new", "--name", "C", "--out", filepath.Join(dir, "c")},
	} {
		if code, out := run(bad...); code == 0 {
			t.Errorf("%v: %s", bad, out)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "c")); err == nil {
		t.Error("a refused command left a key")
	}
	// A copy on a stick that knows no modes is checked all the same. serve takes none such.
	stick := filepath.Join(dir, "stick.key")
	key, _ := os.ReadFile(a)
	os.WriteFile(stick, key, 0o600)
	os.Chmod(stick, 0o755)
	code, ss := run("show", stick)
	if code != 0 || !strings.Contains(ss, "a private key, whole") || !strings.Contains(ss, "mode 0600") || field(ss, "key id:") != field(sa, "key id:") {
		t.Errorf("%d %s", code, ss)
	}
	if strings.Contains(sa, "mode 0600") {
		t.Errorf("of a key that is right: %s", sa)
	}
	if _, err := goahead.ReadPrivate(stick); err == nil {
		t.Error("serve would take it")
	}
	damaged := bytes.Replace(key, []byte(`"private": "`), []byte(`"private": "AAAA`), 1)
	os.WriteFile(stick, damaged, 0o755)
	if code, out := run("show", stick); code == 0 || strings.Contains(out, "whole\n") {
		t.Errorf("a damaged copy: %s", out)
	}
	secret := field(string(key), `"private": `)
	if len(secret) < 40 {
		t.Fatalf("no private key in %d bytes", len(key))
	}
	if strings.Contains(sa+pa+ss, strings.Trim(secret, `",`)) {
		t.Error("show printed the private key")
	}
}

func TestServesKeyFlags(t *testing.T) {
	dir, _ := filepath.EvalSymlinks(t.TempDir())
	repo, state, keys := filepath.Join(dir, "repo"), filepath.Join(dir, "state"), filepath.Join(dir, "keys")
	for _, d := range []string{repo, state, keys} {
		os.Mkdir(d, 0o700)
	}
	var out bytes.Buffer
	mk := func(p, name, from string) string {
		args := []string{"new", "--name", name, "--out", p}
		if from != "" {
			args = append(args, "--system-from", from+".pub")
		}
		if builderKey(args, &out, &out) != 0 {
			t.Fatal(out.String())
		}
		return p
	}
	a := mk(filepath.Join(keys, "a"), "a", "")
	b := mk(filepath.Join(keys, "b"), "b", a)
	b2 := mk(filepath.Join(keys, "b2"), "b", a)
	alien := mk(filepath.Join(keys, "alien"), "b", "")
	inRepo := mk(filepath.Join(repo, "k"), "a", "")
	inState := mk(filepath.Join(state, "k"), "a", "")
	copied := filepath.Join(keys, "a2.pub")
	data, _ := os.ReadFile(a + ".pub")
	os.WriteFile(copied, data, 0o644)

	try := func(args ...string) error {
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		f := addRemoteFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		wd, _ := os.Getwd()
		relRepo, err := filepath.Rel(wd, repo) // --repo comes as it was typed
		if err != nil {
			t.Fatal(err)
		}
		k, err := f.keys("a", relRepo, state)
		if err == nil && (k.key == nil) != (len(args) == 0) {
			t.Errorf("%v: key %v", args, k.key)
		}
		return err
	}
	for _, good := range [][]string{nil, {"--signing-key", a}, {"--signing-key", a, "--builder-key", b + ".pub"}} {
		if err := try(good...); err != nil {
			t.Errorf("%v: %v", good, err)
		}
	}
	for _, c := range []struct {
		want string
		args []string
	}{
		{"needs --signing-key", []string{"--builder-key", b + ".pub"}},
		{"is the key of b", []string{"--signing-key", b}},
		{"needs the private one", []string{"--signing-key", a + ".pub"}},
		{"is the private key", []string{"--signing-key", a, "--builder-key", b}},
		{"for system", []string{"--signing-key", a, "--builder-key", alien + ".pub"}},
		{"given twice", []string{"--signing-key", a, "--builder-key", copied}},
		{"two different keys", []string{"--signing-key", a, "--builder-key", b + ".pub", "--builder-key", b2 + ".pub"}},
		{"keep it elsewhere", []string{"--signing-key", inRepo}},
		{"keep it elsewhere", []string{"--signing-key", inState}},
		{"keep it elsewhere", []string{"--signing-key", a, "--builder-key", inRepo + ".pub"}},
		{"keep it elsewhere", []string{"--signing-key", "/usr/share/k"}},
	} {
		if err := try(c.args...); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%v: %v, want %q", c.args, err, c.want)
		}
	}
	// Without --remote both are refused: nothing would be signed.
	for _, n := range []string{"--signing-key", "--builder-key"} {
		fs := flag.NewFlagSet("serve", flag.ContinueOnError)
		f := addRemoteFlags(fs)
		fs.Parse([]string{n, a})
		if _, _, err := f.build(fs, repo, state); err == nil || !strings.Contains(err.Error(), n) {
			t.Errorf("%s without --remote: %v", n, err)
		}
	}
	if hp := sandbox.HostPaths(); len(hp) < 5 || hp[0] != "/usr" {
		t.Errorf("%v", hp)
	}
}
