package covers

import (
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
)

// applications are the browsers AID can take pictures with, in order.
var applications = []string{
	"Google Chrome.app/Contents/MacOS/Google Chrome",
	"Microsoft Edge.app/Contents/MacOS/Microsoft Edge",
	"Brave Browser.app/Contents/MacOS/Brave Browser",
	"Chromium.app/Contents/MacOS/Chromium",
}

// FindBrowser returns the first installed browser, or an empty string. It
// looks in the two application folders only and downloads nothing.
func FindBrowser(home string) string {
	folders := []string{"/Applications"}
	if filepath.IsAbs(home) {
		folders = append(folders, filepath.Join(home, "Applications"))
	}
	for _, name := range applications {
		for _, folder := range folders {
			path := filepath.Join(folder, name)
			if info, err := os.Stat(path); err == nil && info.Mode().IsRegular() && info.Mode().Perm()&0o111 != 0 {
				return path
			}
		}
	}
	return ""
}

func ownGroup(cmd *exec.Cmd) { cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true} }

func endGroup(cmd *exec.Cmd) { syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
