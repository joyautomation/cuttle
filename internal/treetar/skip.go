// Package treetar holds what both ends of a runner upload agree on about a
// tree: which paths are tool output that neither the
// packer (on the runner) nor ingest (on Cuttle) takes, and the path rules
// Unpack (Cuttle's) and Pack (the runner's) share. It imports only the
// standard library and runnerapi, so internal/runner may use it.
package treetar

import (
	"bytes"
	"strings"
)

// Skip reports whether p is output the agent's tools leave in a tree
// (naut's retained state, audit log and build output, an HMI's
// dependencies and build): never taken, and never a deletion. The list is
// Cuttle's own, in code; the tree's .gitignore means nothing to ingest.
// A path under a skipped directory is skipped too, so a packer that checks
// each file, and ingest checking main's entries, agree with a walk that
// stops at the directory. A built binary (an ELF file, IsELF) anywhere is
// skipped too.
func Skip(p string) bool {
	parts := strings.Split(p, "/")
	for _, c := range parts {
		if c == "node_modules" || c == ".svelte-kit" {
			return true
		}
	}
	if len(parts) >= 3 && parts[0] == "units" {
		rest := strings.Join(parts[2:], "/")
		if rest == "retain.json" {
			return true
		}
		for _, d := range []string{"audit", "hmi/build"} {
			if rest == d || strings.HasPrefix(rest, d+"/") {
				return true
			}
		}
	}
	return false
}

// ELFMagic is the start of every ELF file.
const ELFMagic = "\x7fELF"

// IsELF reports whether a file starting with head is a built binary, which
// both ends skip like Skip's paths. head needs only its first 4 bytes.
func IsELF(head []byte) bool { return bytes.HasPrefix(head, []byte(ELFMagic)) }
