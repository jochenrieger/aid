// Package toolavailability checks optional tool metadata without executing a
// macOS developer front end that could offer to install Command Line Tools.
package toolavailability

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type Metadata struct {
	Stat     func(string) (fs.FileMode, error)
	Lstat    func(string) (fs.FileMode, error)
	Readlink func(string) (string, error)
}

func System() Metadata {
	mode := func(stat func(string) (os.FileInfo, error)) func(string) (fs.FileMode, error) {
		return func(path string) (fs.FileMode, error) {
			info, err := stat(path)
			if err != nil {
				return 0, err
			}
			return info.Mode(), nil
		}
	}
	return Metadata{Stat: mode(os.Stat), Lstat: mode(os.Lstat), Readlink: os.Readlink}
}

func clean(path string) bool {
	return filepath.IsAbs(path) && filepath.Clean(path) == path && !strings.ContainsAny(path, "\x00\r\n")
}

func (m Metadata) executable(path string) bool {
	if m.Stat == nil {
		return false
	}
	mode, err := m.Stat(path)
	return err == nil && mode.IsRegular() && mode.Perm()&0111 != 0
}

// resolve follows aliases in the executable and its parent directories. The
// final executable is separately checked by Stat; Readlink's not-a-link answer
// is not an existence test. Bounds also reject cyclic aliases.
func (m Metadata) resolve(path string) string {
	if !clean(path) || m.Readlink == nil {
		return ""
	}
	for links := 0; links < 40; links++ {
		parts := strings.Split(strings.TrimPrefix(path, "/"), "/")
		prefix := "/"
		changed := false
		for i, part := range parts {
			prefix = filepath.Join(prefix, part)
			target, err := m.Readlink(prefix)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.EINVAL) {
				continue
			}
			if err != nil || target == "" {
				return ""
			}
			if !filepath.IsAbs(target) {
				target = filepath.Join(filepath.Dir(prefix), target)
			}
			path = filepath.Join(append([]string{target}, parts[i+1:]...)...)
			if !clean(path) {
				return ""
			}
			changed = true
			break
		}
		if !changed {
			return path
		}
	}
	return ""
}

// DeveloperDirectory mirrors the metadata selection used by xcode-select.
// developerOverride is DEVELOPER_DIR from the command's actual environment,
// empty for the operator's env -i jobs and doctor's sanitized version probes.
func (m Metadata) DeveloperDirectory(developerOverride string) string {
	if m.Lstat == nil || m.Readlink == nil {
		return ""
	}
	candidate := developerOverride
	if candidate == "" {
		var err error
		candidate, err = m.Readlink("/var/db/xcode_select_link")
		if errors.Is(err, fs.ErrNotExist) {
			candidate = "/Library/Developer/CommandLineTools"
		} else if err != nil {
			return ""
		}
	} else if strings.HasSuffix(candidate, ".app") {
		candidate = filepath.Join(candidate, "Contents", "Developer")
	}
	if !clean(candidate) {
		return ""
	}
	if mode, err := m.Lstat(candidate); err == nil && mode.IsDir() {
		return candidate
	}
	return ""
}

// Available proves a matching executable backs any /usr/bin Git or Python
// front end, including aliases to it. It does not probe a tool or read files.
func (m Metadata) Available(path, developerOverride string) bool {
	if !clean(path) || !m.executable(path) {
		return false
	}
	resolved := m.resolve(path)
	if resolved == "" {
		return false
	}
	name := ""
	for _, candidate := range []string{path, resolved} {
		if candidate == "/usr/bin/git" || candidate == "/usr/bin/python3" {
			name = filepath.Base(candidate)
		}
	}
	if name == "" {
		return true
	}
	developer := m.DeveloperDirectory(developerOverride)
	if developer == "" {
		return false
	}
	for _, prefix := range []string{"usr/bin", "Toolchains/XcodeDefault.xctoolchain/usr/bin"} {
		backing := filepath.Join(developer, prefix, name)
		resolvedBacking := m.resolve(backing)
		if m.executable(backing) && resolvedBacking != "" && resolvedBacking != "/usr/bin/git" && resolvedBacking != "/usr/bin/python3" {
			return true
		}
	}
	return false
}
