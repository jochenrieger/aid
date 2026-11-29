package web

import (
	"embed"
	"io/fs"
)

//go:embed static/*
var content embed.FS

// Assets is passed to api.New. S3 replaces static files without changing the
// cached API, authentication or embedding interface.
func Assets() fs.FS {
	assets, err := fs.Sub(content, "static")
	if err != nil {
		panic(err)
	}
	return assets
}
