package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestCuttleCheckExitCodes(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "units", "u"), 0o755)
	os.WriteFile(filepath.Join(d, "units", "u", "nautilus.yaml"), []byte("name: u\n"), 0o644)
	os.WriteFile(filepath.Join(d, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n"), 0o644)
	if c := runCheck([]string{d}); c != 0 {
		t.Fatalf("clean: %d", c)
	}
	os.WriteFile(filepath.Join(d, "units", "u", "nautilus.yaml"), []byte("tls: /etc/x\n"), 0o644)
	if c := runCheck([]string{d}); c != 1 {
		t.Fatalf("findings: %d", c)
	}
	if c := runCheck([]string{filepath.Join(d, "nope")}); c != 2 {
		t.Fatalf("fault: %d", c)
	}
	if c := runCheck([]string{"a", "b"}); c != 2 {
		t.Fatalf("usage: %d", c)
	}
}

func TestCuttleCheckWarningExitsZero(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "units", "u"), 0o755)
	os.WriteFile(filepath.Join(d, "units", "u", "nautilus.yaml"), []byte("name: u\ntags:\n  - { name: A, role: input, type: REAL }\n"), 0o644)
	os.WriteFile(filepath.Join(d, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n"), 0o644)
	if c := runCheck([]string{d}); c != 0 {
		t.Fatalf("warning only: %d", c)
	}
}

func TestCuttleCheckOnlyWarnsOfAValueThatNothingKeeps(t *testing.T) {
	d := t.TempDir()
	os.MkdirAll(filepath.Join(d, "units", "u"), 0o755)
	os.WriteFile(filepath.Join(d, "units", "u", "nautilus.yaml"), []byte("name: u\ntags: [{ name: A, role: state, init: 1, retain: true }]\n"), 0o644)
	os.WriteFile(filepath.Join(d, "system.yaml"), []byte("version: 1\ninstances: [{name: a}]\nassign: [{unit: u, on: a}]\n"), 0o644)
	if c := runCheck([]string{d}); c != 0 {
		t.Fatalf("exit %d", c)
	}
}
