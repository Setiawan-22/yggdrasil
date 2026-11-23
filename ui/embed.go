// Package ui embeds the static SvelteKit SPA build output for single-binary distribution.
package ui

import (
	"embed"
	"io/fs"
)

//go:embed all:build
var embeddedBuild embed.FS

// FS returns the embedded static SPA filesystem rooted at ui/build.
func FS() fs.FS {
	sub, err := fs.Sub(embeddedBuild, "build")
	if err != nil {
		return nil
	}
	return sub
}
