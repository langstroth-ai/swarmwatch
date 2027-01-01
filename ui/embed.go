// Package ui embeds the built web UI (ui/dist, produced by `npm run build`).
// When the UI has not been built, Assets has no index.html and the server
// shows a short placeholder instead.
package ui

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var dist embed.FS

// Assets returns the built UI rooted at dist/.
func Assets() fs.FS {
	sub, err := fs.Sub(dist, "dist")
	if err != nil {
		panic(err) // dist is embedded at compile time; this cannot fail
	}
	return sub
}
