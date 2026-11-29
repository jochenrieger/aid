//go:build darwin && cgo

package artifactscan

/*
#include <errno.h>
#include <fcntl.h>
#include <spawn.h>
#include <stdlib.h>
#include <unistd.h>

// Darwin's /dev/fd directory nodes cannot be used as cwd. fchdir in the spawn
// actions anchors git directly to the verified open directory descriptor
// without resolving any pathname or ancestor component.
static int aid_artifactscan_spawn_git(int dirfd, const char *binary, char *const argv[], char *const env[], int in_fd, int out_fd, int err_fd, pid_t *pid) {
	posix_spawn_file_actions_t actions;
	posix_spawnattr_t attr;
	int err = posix_spawn_file_actions_init(&actions);
	if (err) return err;
	err = posix_spawnattr_init(&attr);
	if (err) {
		posix_spawn_file_actions_destroy(&actions);
		return err;
	}
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
	if (!(err = posix_spawnattr_setflags(&attr, POSIX_SPAWN_SETPGROUP | POSIX_SPAWN_CLOEXEC_DEFAULT)) &&
	    !(err = posix_spawnattr_setpgroup(&attr, 0)) &&
	    !(err = posix_spawn_file_actions_addfchdir_np(&actions, dirfd))) {
		if (in_fd >= 0) {
			err = posix_spawn_file_actions_adddup2(&actions, in_fd, 0);
		} else {
			err = posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0);
		}
		if (!err &&
		    !(err = posix_spawn_file_actions_adddup2(&actions, out_fd, 1)) &&
		    !(err = posix_spawn_file_actions_adddup2(&actions, err_fd, 2))) {
			err = posix_spawn(pid, binary, &actions, &attr, argv, env);
		}
	}
#pragma clang diagnostic pop
	posix_spawnattr_destroy(&attr);
	posix_spawn_file_actions_destroy(&actions);
	return err;
}
*/
import "C"

import (
	"context"
	"fmt"
	"io"
	"os"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

func anchoredGitSupported() bool { return true }

func spawnGitInDir(ctx context.Context, repoDir *os.File, executable, repository string, args, env []string, input []byte) (gitResult, error) {
	if repoDir == nil {
		return spawnGitByPath(ctx, executable, repository, args, env, input)
	}
	if err := ctx.Err(); err != nil {
		return gitResult{}, err
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return gitResult{}, err
	}
	defer outR.Close()

	errR, errW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return gitResult{}, err
	}
	defer errR.Close()

	var inR, inW *os.File
	inFD := C.int(-1)
	if len(input) > 0 {
		inR, inW, err = os.Pipe()
		if err != nil {
			outW.Close()
			errW.Close()
			return gitResult{}, err
		}
		inFD = C.int(inR.Fd())
	}

	fullArgs := append([]string{executable, "-c", "core.fsmonitor=false", "-c", "protocol.allow=never"}, args...)
	argv := make([]*C.char, 0, len(fullArgs)+1)
	for _, a := range fullArgs {
		if strings.ContainsRune(a, 0) {
			outW.Close()
			errW.Close()
			if inR != nil {
				inR.Close()
				inW.Close()
			}
			for _, p := range argv {
				C.free(unsafe.Pointer(p))
			}
			return gitResult{}, fmt.Errorf("Git argument contains NUL")
		}
		argv = append(argv, C.CString(a))
	}
	for _, p := range argv {
		defer C.free(unsafe.Pointer(p))
	}
	argv = append(argv, nil)

	cenv := make([]*C.char, 0, len(env)+1)
	for _, v := range env {
		if strings.ContainsRune(v, 0) {
			outW.Close()
			errW.Close()
			if inR != nil {
				inR.Close()
				inW.Close()
			}
			for _, p := range cenv {
				C.free(unsafe.Pointer(p))
			}
			return gitResult{}, fmt.Errorf("Git environment contains NUL")
		}
		cenv = append(cenv, C.CString(v))
	}
	for _, p := range cenv {
		defer C.free(unsafe.Pointer(p))
	}
	cenv = append(cenv, nil)

	var pid C.pid_t
	syscall.ForkLock.RLock()
	code := C.aid_artifactscan_spawn_git(C.int(repoDir.Fd()), argv[0], &argv[0], &cenv[0], inFD, C.int(outW.Fd()), C.int(errW.Fd()), &pid)
	syscall.ForkLock.RUnlock()
	runtime.KeepAlive(repoDir)
	runtime.KeepAlive(outW)
	runtime.KeepAlive(errW)
	runtime.KeepAlive(inR)
	outW.Close()
	errW.Close()
	if inR != nil {
		inR.Close()
	}
	if code != 0 {
		if inW != nil {
			inW.Close()
		}
		return gitResult{}, syscall.Errno(code)
	}

	process, err := os.FindProcess(int(pid))
	if err != nil {
		if inW != nil {
			inW.Close()
		}
		_ = syscall.Kill(-int(pid), syscall.SIGKILL)
		return gitResult{}, err
	}

	killGroup := func() {
		_ = syscall.Kill(-int(pid), syscall.SIGKILL)
	}

	inDone := make(chan struct{})
	if inW != nil {
		go func() {
			defer close(inDone)
			_, _ = inW.Write(input)
			_ = inW.Close()
		}()
	} else {
		close(inDone)
	}

	type capture struct {
		data     []byte
		overflow bool
		err      error
	}
	outCh := make(chan capture, 1)
	go func() {
		b, rerr := io.ReadAll(io.LimitReader(outR, gitOutputLimit+1))
		if len(b) > gitOutputLimit {
			killGroup()
			outCh <- capture{overflow: true}
			return
		}
		outCh <- capture{data: b, err: rerr}
	}()

	errCh := make(chan []byte, 1)
	go func() {
		b, _ := io.ReadAll(io.LimitReader(errR, gitStderrLimit))
		_, _ = io.Copy(io.Discard, errR)
		errCh <- b
	}()

	type waited struct {
		state *os.ProcessState
		err   error
	}
	done := make(chan waited, 1)
	go func() {
		st, werr := process.Wait()
		done <- waited{state: st, err: werr}
	}()

	var completion waited
	select {
	case completion = <-done:
	case <-ctx.Done():
		killGroup()
		if inW != nil {
			_ = inW.Close()
		}
		completion = <-done
	}

	timer := time.AfterFunc(time.Second, func() {
		_ = outR.Close()
		_ = errR.Close()
		if inW != nil {
			_ = inW.Close()
		}
	})
	defer timer.Stop()

	out := <-outCh
	stderrData := <-errCh
	<-inDone

	if ctx.Err() != nil {
		return gitResult{}, ctx.Err()
	}
	if out.overflow {
		return gitResult{}, errGitOutputLimit
	}
	if completion.err != nil {
		return gitResult{}, completion.err
	}
	if out.err != nil {
		return gitResult{}, out.err
	}
	exitCode := 0
	if completion.state != nil {
		exitCode = completion.state.ExitCode()
	}
	return gitResult{output: out.data, stderr: stderrData, code: exitCode}, nil
}
