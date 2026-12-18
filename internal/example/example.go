// Package example holds the example plant `cuttle init --example` seeds a
// new system repo with: remote-fleet, a SCADA unit and three field units, all
// on the memory driver, so it runs on any machine without hardware.
package example

import "embed"

// Plants maps an example's name to its files, rooted at remote-fleet/.
//
//go:embed all:remote-fleet
var Plants embed.FS

// Names lists the examples.
var Names = []string{"remote-fleet"}
