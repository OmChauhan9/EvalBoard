// Package web serves the locally built dashboard from the EvalBoard binary.
package web

import (
	"embed"
	"io/fs"
	"net/http"
)

// Keep CLI-only builds usable before npm has installed any dependencies.
//
//go:embed static
var files embed.FS

func Handler() http.Handler {
	root := "static"
	if _, err := files.ReadFile("static/dist/index.html"); err == nil {
		root = "static/dist"
	}
	ui, err := fs.Sub(files, root)
	if err != nil {
		panic(err)
	}
	return http.FileServerFS(ui)
}
