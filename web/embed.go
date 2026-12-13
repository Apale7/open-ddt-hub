package web

import (
	"embed"
	"io/fs"
)

//go:embed all:dist
var distFS embed.FS

// PowerMethodsJSON is shared by the native game window and the Vue workbench.
//
//go:embed src/utils/powerMethods.json
var PowerMethodsJSON string

// DistFS returns the compiled Vue 3 frontend filesystem rooted at web/dist.
func DistFS() (fs.FS, error) {
	return fs.Sub(distFS, "dist")
}
