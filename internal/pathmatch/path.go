// Package pathmatch compares paths for filesystem exclusion rules.
package pathmatch

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

const foldCase = runtime.GOOS == "darwin" || runtime.GOOS == "windows"

// Equal compares path spellings conservatively on systems with commonly
// case-insensitive filesystems, even on their case-sensitive volumes.
func Equal(a, b string) bool {
	if foldCase {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// Contains reports whether absolute child is parent or below it.
func Contains(parent, child string) bool {
	if !filepath.IsAbs(parent) || !filepath.IsAbs(child) {
		return false
	}
	parent = filepath.Clean(parent)
	child = filepath.Clean(child)
	if _, exact := Relative(parent, child); exact {
		return true
	}
	return foldCase && AnyAncestor(child, func(p string) bool { return Equal(p, parent) })
}

// AnyAncestor visits a clean absolute path and each parent up to the volume root.
func AnyAncestor(path string, match func(string) bool) bool {
	if path == "" {
		return false
	}
	path = filepath.Clean(path)
	for {
		if match(path) {
			return true
		}
		parent := filepath.Dir(path)
		if parent == path {
			return false
		}
		path = parent
	}
}

// ContainsDirectory supplements lexical containment with identity checks.
// Use it for refusals only. It does not prove no-follow traversal or grant
// access to a path.
func ContainsDirectory(parent, child string) bool {
	if !filepath.IsAbs(parent) || !filepath.IsAbs(child) {
		return false
	}
	parent = filepath.Clean(parent)
	child = filepath.Clean(child)
	if Contains(parent, child) {
		return true
	}
	info, err := os.Stat(parent)
	if err != nil || !info.IsDir() {
		return false
	}
	return AnyAncestor(child, func(p string) bool {
		i, err := os.Stat(p)
		return err == nil && i.IsDir() && os.SameFile(info, i)
	})
}

// Overlaps reports directory containment in either direction.
func Overlaps(a, b string) bool {
	return ContainsDirectory(a, b) || ContainsDirectory(b, a)
}

// Relative returns the exact relative spelling under a bound root. Alternate
// spellings may trigger an exclusion, but cannot extend a read grant.
func Relative(root, path string) (string, bool) {
	if root == "" || path == "" {
		return "", false
	}
	root = filepath.Clean(root)
	path = filepath.Clean(path)
	if root == path {
		return ".", true
	}
	separator := string(filepath.Separator)
	return strings.CutPrefix(path, strings.TrimSuffix(root, separator)+separator)
}
