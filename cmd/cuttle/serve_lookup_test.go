package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/joyautomation/cuttle/internal/front"
	"github.com/joyautomation/cuttle/internal/runnerapi"
	"github.com/joyautomation/cuttle/internal/runnertoken"
)

// A runner stops for good when its token is refused, so a token file that serve
// can't read, which may be over in a minute, must not look like that.
func TestLookupTellsABadTokenFromABadFile(t *testing.T) {
	state := t.TempDir()
	if err := os.Chmod(state, 0o700); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(state, "out")
	if _, err := runnertoken.Add(state, runnertoken.Spec{Name: "box", Owner: "admin", Auth: runnerapi.AuthAPIKey}, out, time.Now()); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	tok := string(b[:len(b)-1])
	reg := runnertoken.OpenRegistry(state)
	reg.Logf = t.Logf
	look := lookup(reg)
	if c, err := look(tok); err != nil || c.Name != "box" {
		t.Fatalf("a good token: %+v %v", c, err)
	}
	file := filepath.Join(state, runnertoken.FileName)
	if err := os.Chmod(file, 0o644); err != nil { // others could read it: not trusted
		t.Fatal(err)
	}
	if _, err := look(tok); !errors.Is(err, front.ErrTokenFile) {
		t.Errorf("a file that isn't trusted: %v", err)
	}
	if err := os.Chmod(file, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runnertoken.Revoke(state, "box", time.Now()); err != nil {
		t.Fatal(err)
	}
	if _, err := look(tok); err == nil || errors.Is(err, front.ErrTokenFile) {
		t.Errorf("a revoked token: %v", err)
	}
}
