package artifacts

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
)

var errUnsafe = errors.New("inventory-unsafe")

// checkAncestors requires real directories owned by root or the current
// user. A root-owned sticky temp root can contain a user's development build.
func checkAncestors(directory string, private bool) error {
	if !filepath.IsAbs(directory) || filepath.Clean(directory) != directory {
		return errUnsafe
	}
	sep := string(filepath.Separator)
	current := filepath.VolumeName(directory) + sep
	parts := strings.Split(strings.TrimPrefix(directory, current), sep)
	currentUID := uint32(os.Getuid())
	for _, part := range parts {
		current = filepath.Join(current, part)
		info, err := os.Lstat(current)
		if err != nil {
			return err
		}
		uid, ok := fileUID(info)
		mode := info.Mode()
		if !ok || !trustedDirectory(mode, uid, currentUID, current) {
			return errUnsafe
		}
		if current == directory && private && (mode&(os.ModePerm|os.ModeSetuid|os.ModeSetgid|os.ModeSticky) != 0700 || uid != currentUID) {
			return errUnsafe
		}
	}
	return nil
}

func trustedDirectory(mode os.FileMode, uid, currentUID uint32, path string) bool {
	if !mode.IsDir() || (uid != 0 && uid != currentUID) || mode&(os.ModeSetuid|os.ModeSetgid) != 0 {
		return false
	}
	if mode&os.ModeSticky != 0 {
		return uid == 0 && (path == "/tmp" || path == "/private/tmp" || path == "/var/tmp" || path == "/private/var/tmp")
	}
	return mode.Perm()&0022 == 0
}

func inspectInventory(directory string) (os.FileInfo, error) {
	if err := checkAncestors(directory, true); err != nil {
		return nil, err
	}
	info, err := os.Lstat(filepath.Join(directory, "inventory.json"))
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !owned(info) {
		return nil, errUnsafe
	}
	if info.Size() > FileLimit {
		return nil, errors.New("inventory-size-limit")
	}
	return info, nil
}

func readInventory(directory string, expected os.FileInfo) (jsonData []byte, err error) {
	file, err := openNoFollow(filepath.Join(directory, "inventory.json"))
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() || info.Mode().Perm() != 0600 || !owned(info) || !os.SameFile(info, expected) {
		return nil, errUnsafe
	}
	if info.Size() > FileLimit {
		return nil, errors.New("inventory-size-limit")
	}
	data, err := io.ReadAll(io.LimitReader(file, FileLimit+1))
	if err != nil {
		return nil, err
	}
	if len(data) > FileLimit {
		return nil, errors.New("inventory-size-limit")
	}
	return data, nil
}

// The collector belongs to the running dashboard's immutable release (or
// development generation). Never search cwd, PATH or the stable user CLI.
func trustedTool(tool string) bool {
	if !filepath.IsAbs(tool) || filepath.Clean(tool) != tool {
		return false
	}
	if checkAncestors(filepath.Dir(tool), false) != nil {
		return false
	}
	info, err := os.Lstat(tool)
	return err == nil && info.Mode().IsRegular() && owned(info) &&
		info.Mode().Perm()&0100 != 0 && info.Mode().Perm()&0022 == 0 &&
		info.Mode()&(os.ModeSetuid|os.ModeSetgid) == 0
}

func resolveTool() string {
	executable, _ := os.Executable()
	return toolFor(executable)
}

func toolFor(executable string) string {
	if !filepath.IsAbs(executable) || filepath.Clean(executable) != executable {
		return ""
	}
	candidate := filepath.Join(filepath.Dir(executable), "agent-artifacts")
	if trustedTool(candidate) {
		return candidate
	}
	return ""
}
