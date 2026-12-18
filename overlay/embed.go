// Package overlay embeds the built overlay (overlay/dist) into the binary.
// Run `npm run build` in overlay/ before `go build` to put it there; a bare
// checkout embeds only the placeholder and serves a 404 for overlay.js.
package overlay

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Dist is the built overlay, rooted at its files (overlay.js, ...).
func Dist() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err)
	}
	return sub
}
