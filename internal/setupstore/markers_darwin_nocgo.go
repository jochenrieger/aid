//go:build darwin && !cgo

package setupstore

import (
	"os"
	"path/filepath"
	"syscall"
)

func markersAtFD(_ int, path string, want Evidence) (git, projectYML bool) {
	root, err := os.OpenRoot(path)
	if err != nil {
		return false, false
	}
	defer root.Close()
	info, err := root.Stat(".")
	if err != nil {
		return false, false
	}
	openStat, ok := info.Sys().(*syscall.Stat_t)
	if !ok || statProof(*openStat).Evidence() != want {
		return false, false
	}
	if marker, err := root.Lstat(".git"); err == nil {
		git = marker.IsDir() || marker.Mode().IsRegular()
	}
	if marker, err := root.Lstat("PROJECT.yml"); err == nil {
		projectYML = marker.Mode().IsRegular()
	}
	return git, projectYML
}

func inspectChildAtFD(_ int, parentPath, name string) Child {
	return inspectChild(filepath.Join(parentPath, name), name)
}
