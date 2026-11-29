package web

import (
	"bytes"
	_ "embed"
	"errors"
	"io/fs"
	"regexp"
	"strings"
	"time"
)

//go:embed dev-reload.js
var reloadScript string

// DevelopmentAssets overlays only embedded public files. It never serves the
// repository or reads state from disk. The revision is a public random nonce,
// unrelated to authentication, host data or the Git revision.
func DevelopmentAssets(revision string) (fs.FS, error) {
	if !regexp.MustCompile(`^[a-f0-9]{32}$`).MatchString(revision) {
		return nil, errors.New("invalid development reload identity")
	}
	assets := Assets()
	overlay := map[string][]byte{
		"__dev/revision.json": []byte(`{"revision":"` + revision + `"}`),
		"__dev/reload.js":     []byte(strings.ReplaceAll(reloadScript, "__AID_DEV_REVISION__", revision)),
	}
	body, err := fs.ReadFile(assets, "index.html")
	if err != nil {
		return nil, err
	}
	overlay["index.html"] = bytes.Replace(body, []byte("</head>"), []byte("<script type=\"module\" src=\"/__dev/reload.js\"></script>\n</head>"), 1)
	return developmentFS{FS: assets, overlay: overlay}, nil
}

type developmentFS struct {
	fs.FS
	overlay map[string][]byte
}

func (d developmentFS) Open(name string) (fs.File, error) {
	if data, ok := d.overlay[name]; ok {
		return &developmentFile{Reader: bytes.NewReader(data), name: name}, nil
	}
	return d.FS.Open(name)
}

type developmentFile struct {
	*bytes.Reader
	name string
}

func (f *developmentFile) Close() error               { return nil }
func (f *developmentFile) Stat() (fs.FileInfo, error) { return f, nil }
func (f *developmentFile) Name() string               { return f.name }
func (f *developmentFile) Mode() fs.FileMode          { return 0444 }
func (f *developmentFile) ModTime() time.Time         { return time.Time{} }
func (f *developmentFile) IsDir() bool                { return false }
func (f *developmentFile) Sys() any                   { return nil }
