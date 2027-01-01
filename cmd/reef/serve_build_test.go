package main

import (
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"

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
