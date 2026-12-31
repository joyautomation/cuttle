package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"

	"github.com/joyautomation/cuttle/internal/gitws"
	"github.com/joyautomation/cuttle/internal/remote"
)

// A start says when this machine doesn't hold git to a limit on its memory.
func TestAStartTellsOfAMachineWithoutLimits(t *testing.T) {
	ctx := t.Context()
	dir := t.TempDir()
	sys, token, free := filepath.Join(dir, "sys.git"), filepath.Join(dir, "token"), filepath.Join(dir, "git")
	if err := gitws.Init(ctx, sys); err != nil {
		t.Fatal(err)
	}
	repo, err := gitws.Open(ctx, sys, filepath.Join(dir, "scratch"), nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(token, []byte("x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(free, []byte("#!/bin/sh\n"+gitws.LiftMemory+"\nexec "+git+" \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for with, tells := range map[string]bool{git: false, free: true} {
		r, err := remote.New(remote.Config{Git: with, URL: "file:///nowhere", TokenFile: token, GitDir: sys, Scratch: filepath.Join(dir, "remote"), NoCI: true, Exe: "/bin/true"})
		if err != nil {
			t.Fatal(err)
		}
		var log []string
		// What comes after it is of no matter here: there is no main.
		startSigning(ctx, r, signingKeys{}, nil, repo, func(f string, _ ...any) { log = append(log, f) }) //nolint:errcheck
		if slices.Contains(log, noLimits) != tells {
			t.Errorf("%s: %q", with, log)
		}
	}
}
