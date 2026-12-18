package treetar

import "testing"

func TestSkip(t *testing.T) {
	yes := []string{
		"node_modules", "hmi/node_modules/x/y.js", "units/lift/hmi/.svelte-kit/a",
		"units/lift/retain.json", "units/lift/audit", "units/lift/audit/2026.log",
		"units/lift/hmi/build", "units/lift/hmi/build/index.html",
	}
	no := []string{
		"retain.json", "units/retain.json", "units/lift/x/retain.json", "units/lift/auditx",
		"units/lift/hmi/builds", "units/lift/hmi/src/build.ts", "system.yaml", "audit/x",
	}
	for _, p := range yes {
		if !Skip(p) {
			t.Errorf("Skip(%q) = false", p)
		}
	}
	for _, p := range no {
		if Skip(p) {
			t.Errorf("Skip(%q) = true", p)
		}
	}
}

func TestIsELF(t *testing.T) {
	if !IsELF([]byte("\x7fELF\x02\x01")) || IsELF([]byte("\x7fEL")) || IsELF([]byte("#!/bin/sh")) || IsELF(nil) {
		t.Error("IsELF")
	}
}
