package main

import (
	"flag"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/joyautomation/reef/internal/follow"
	"github.com/joyautomation/reef/internal/gitws"
	"github.com/joyautomation/reef/internal/goahead"
	"github.com/joyautomation/reef/internal/instance"
	"github.com/joyautomation/reef/internal/reconcile"
	"github.com/joyautomation/reef/internal/remote"
	"github.com/joyautomation/reef/internal/sandbox"
	"github.com/joyautomation/reef/internal/serve"
	"github.com/joyautomation/reef/internal/twin"
)

// Signing is a step of its own: whatever else a builder needs is there or has failed before it, and until then
// neither the git server nor the system repo has anything signed.
func TestNothingIsSignedBeforeAllElseIsThere(t *testing.T) {
	ctx, dir := t.Context(), t.TempDir()
	at := func(n string) string { return filepath.Join(dir, n) }
	for _, r := range []string{"system.git", "server.git"} {
		if err := gitws.Init(ctx, at(r)); err != nil {
			t.Fatal(err)
		}
	}
	seedRepo(t, at("system.git"), map[string]string{"system.yaml": "version: 1\ninstances: [{name: a}]\nassign: []\nroles: [{role: builder, on: a}]\n"})
	gitOut(t, at("system.git"), "push", "-q", at("server.git"), "main:main") // so the look at a start signs for it
	if err := os.WriteFile(at("token"), []byte("not-used-by-a-file-url\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	key, err := goahead.NewKey("a", "")
	if err != nil {
		t.Fatal(err)
	}
	rem, err := remote.New(remote.Config{NoCI: true, URL: "file://" + at("server.git"), TokenFile: at("token"), GitDir: at("system.git"), Scratch: at("remote")})
	if err != nil {
		t.Fatal(err)
	}
	signed := func() string {
		return gitOut(t, at("server.git"), "for-each-ref", "refs/reef") + gitOut(t, at("system.git"), "for-each-ref", "refs/reef")
	}
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	b, err := openBuilding(ctx, buildOpts{Name: "a", Repo: at("system.git"), State: at("state"), Origin: "http://127.0.0.1:1", Host: net.ParseIP("127.0.0.1"),
		Sandbox: &sandboxSet{Runner: &sandbox.Bwrap{}, Naut: "/n"}, Remote: rem, Keys: signingKeys{key: key}, RunnerAddr: taken.Addr().String()})
	if err != nil {
		t.Fatal(err)
	}
	defer b.close()
	nauts := &serve.NautHost{}
	inst := &instance.Instance{Name: "a", Nauts: nauts, Rec: &reconcile.Reconciler{Host: nauts}}
	if err := b.join(inst, nil); err == nil {
		t.Error("a builder without twins")
	}
	twins := &twin.Manager{}
	if err := b.join(inst, twins); err != nil {
		t.Fatal(err)
	}
	if inst.Twins != nil || nauts.CheckFields != nil {
		t.Error("the instance was changed before the builder took it")
	}
	if twins.Freed == nil {
		t.Error("the builder isn't told when a twin gives its place back")
	}
	if b.book == nil {
		t.Error("no instance can report to it")
	}
	if err := b.listen(); err == nil || !strings.Contains(err.Error(), "the runners' address") {
		t.Errorf("an address that is taken: %v", err)
	}
	if s := signed(); s != "" {
		t.Errorf("signed before all was there: %s", s)
	}

	if err := b.sign(ctx); err != nil {
		t.Fatal(err)
	}
	if s := signed(); strings.Count(s, "refs/reef/go") != 2 {
		t.Errorf("the last step signed nothing, so this test proves nothing: %q", s)
	}
	b.take()
	if inst.Twins != twins || nauts.CheckFields == nil {
		t.Error("the instance hasn't what a builder has")
	}
}

// A planned start of a promoted instance as an ordinary builder goes by its flags, and says where they aren't what was saved.
func TestAStartSaysWhereItsFlagsArentWhatWasSaved(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	key, err := goahead.NewKey("b", "")
	if err != nil {
		t.Fatal(err)
	}
	line := func(args ...string) string {
		fs := flag.NewFlagSet("", flag.ContinueOnError)
		f := addRemoteFlags(fs)
		if err := fs.Parse(args); err != nil {
			t.Fatal(err)
		}
		return f.unlikeSaved(state)
	}
	same := []string{"--remote", "file:///srv/x.git", "--remote-token-file", "/k/t", "--signing-key", "/k/b", "--remote-ci-check", "two", "--remote-ci-check", "one"}
	if l := line(same...); l != "" {
		t.Errorf("nothing is saved: %s", l)
	}
	d := follow.OpenDir(state)
	if _, err := d.Join(follow.Join{System: key.System, Instance: "b", Builders: []goahead.PublicKey{key.Public()}, Made: time.Now(), First: true}, follow.JoinOpts{Now: time.Now()}); err != nil {
		t.Fatal(err)
	}
	if err := d.SaveBuilds(follow.Builds{By: "ann", At: time.Now(), SigningKey: "/k/b", Remote: "file:///srv/x.git", TokenFile: "/k/t", Checks: []string{"one", "two"}}); err != nil {
		t.Fatal(err)
	}
	if l := line(same...); l != "" {
		t.Errorf("the same: %s", l)
	}
	for _, c := range []struct {
		args []string
		want string
	}{
		{append(slices.Clone(same), "--remote-ci-check", "three"), ": --remote-ci-check. "},
		{append(slices.Clone(same), "--remote-ci-api", "http://127.0.0.1:1", "--remote-ci-repo", "a/b"), ": --remote-ci-api, --remote-ci-repo. "},
		{append(slices.Clone(same), "--remote", "file:///y", "--remote-token-file", "/t", "--signing-key", "/b"), ": --signing-key, --remote, --remote-token-file. "},
		{append(slices.Clone(same[:6]), "--remote-no-ci"), ": --remote-no-ci, --remote-ci-check. "},
	} {
		if l := line(c.args...); !strings.Contains(l, c.want) || !strings.Contains(l, "What this start was given counts") {
			t.Errorf("%v: %s", c.args, l)
		}
	}
}
