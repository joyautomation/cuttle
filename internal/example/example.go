// Package example holds the example plant `cuttle init --example` seeds a
// new system repo with: remote-fleet, a SCADA unit and three field units, all
// on the memory driver, so it runs on any machine without hardware.
package example

import "embed"

// Plants maps an example's name to its files, rooted at remote-fleet/.
//
//go:embed all:remote-fleet
var Plants embed.FS

// EmptyAgents is the AGENTS.md of a system repo made without an example. It names
// nothing of remote-fleet: an agent takes what stands here for the plant it works on.
//
//go:embed empty/AGENTS.md
var EmptyAgents []byte

// Names lists the examples.
var Names = []string{"remote-fleet"}
