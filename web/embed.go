// Package web embeds the compiled SvelteKit 5 static PWA assets into the Go binary.
package web

import (
	"embed"
	"io/fs"
)

//go:embed all:build
var buildFS embed.FS

// DistFS returns the root filesystem of the compiled SvelteKit static build/.
func DistFS() (fs.FS, error) {
	return fs.Sub(buildFS, "build")
}
