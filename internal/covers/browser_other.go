//go:build !darwin

package covers

import "os/exec"

// FindBrowser finds none: pictures are taken on macOS only.
func FindBrowser(string) string { return "" }

func ownGroup(*exec.Cmd) {}

func endGroup(cmd *exec.Cmd) { cmd.Process.Kill() }
