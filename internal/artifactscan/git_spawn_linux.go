//go:build linux

package artifactscan

import (
	"bytes"
	"context"
	"os"
	"os/exec"
)

func anchoredGitSupported() bool { return true }

func spawnGitInDir(ctx context.Context, repoDir *os.File, executable, repository string, args, env []string, input []byte) (gitResult, error) {
	if repoDir == nil {
		return spawnGitByPath(ctx, executable, repository, args, env, input)
	}
	// Child fd 3 points directly to the verified directory inode on Linux.
	cmd := exec.CommandContext(ctx, executable, append([]string{"-c", "core.fsmonitor=false", "-c", "protocol.allow=never", "-C", "/proc/self/fd/3"}, args...)...)
	cmd.ExtraFiles = []*os.File{repoDir}
	cmd.Env = env
	cmd.Stdin = bytes.NewReader(input)
	var output gitOutput
	var stderr boundedStderr
	cmd.Stdout = &output
	cmd.Stderr = &stderr
	configureGitProcess(cmd)
	e := cmd.Run()
	if ctx.Err() != nil {
		return gitResult{}, ctx.Err()
	}
	if output.overflow {
		return gitResult{}, errGitOutputLimit
	}
	if x, ok := e.(*exec.ExitError); ok {
		return gitResult{output: output.buffer.Bytes(), stderr: stderr.buf.Bytes(), code: x.ExitCode()}, nil
	}
	if e != nil {
		return gitResult{}, e
	}
	return gitResult{output: output.buffer.Bytes(), stderr: stderr.buf.Bytes(), code: 0}, nil
}
