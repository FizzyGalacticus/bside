// Package web embeds the static UI (plain HTML, CSS and ES modules; no build
// step) into the binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:static
var files embed.FS

// Static returns the UI rooted at the static directory.
func Static() fs.FS {
	sub, err := fs.Sub(files, "static")
	if err != nil {
		panic(err) // the embed directive guarantees the directory exists
	}
	return sub
}
