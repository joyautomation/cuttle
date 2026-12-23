package main

import "testing"

func TestVersionCommand(t *testing.T) {
	if code := runVersion(nil); code != 0 {
		t.Errorf("version: exit %d", code)
	}
	if code := runVersion([]string{"--short"}); code != 2 {
		t.Errorf("an argument: exit %d, want 2", code)
	}
	if _, ok := commands["version"]; !ok {
		t.Error("cuttle has no version command")
	}
}
