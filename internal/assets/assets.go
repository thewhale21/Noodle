// Package assets embeds card.html, exercises.json and the animated figures.
package assets

import (
	"embed"
	"io/fs"
)

//go:embed all:resources
var files embed.FS

// Icon is the tray and window icon (multi-size .ico, made from the app icon).
//
//go:embed noodle.ico
var Icon []byte

// Resources is the app/Resources folder from the macOS project.
func Resources() fs.FS {
	sub, err := fs.Sub(files, "resources")
	if err != nil {
		panic(err)
	}
	return sub
}
