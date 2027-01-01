// Package nautdocs has two pages of naut's documentation for the agent, which can't look them up elsewhere. They are
// copies, byte for byte, of the files of Nautilus (Apache-2.0) at Commit. naut itself gives only its guide (naut agents). renew.sh copies them anew.
package nautdocs

import _ "embed"

// Commit of Nautilus that the pages are of, the one of overlay/diagram/NAUTILUS_PIN.
const Commit = "8f104cc144cb9f2133b2232af9846a66db30df14"

// Functions is docs/functions.md: the languages, with every function and function block.
//
//go:embed functions.md
var Functions string

// Alarms is website/src/content/docs/guides/alarms.md: alarms in nautilus.yaml.
//
//go:embed alarms.md
var Alarms string
