//go:build unix

package control

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/jochenrieger/aid/internal/platform"
)

// The anchor is this executable in a second role. The supervisor starts it
// as the leader of a new session, hands it one declared command through a
// private pipe and reads its status lines from another. The anchor runs the
// command with the fixed shell, reports the command's exit, and then stays
// until no other process is left in its session. It is no general way to
// execute anything: it only obeys the supervisor that is its parent, and no
// socket request, dashboard route or command line argument reaches it.
const (
	// AnchorCommand is the argument that selects the anchor role.
	AnchorCommand = "anchor"

	anchorShell = "/bin/sh"

	maxAnchorSpec   = 32 << 10
	maxAnchorStatus = 4 << 10

	// Status lines, one event each.
	anchorSpawned = "spawned"
	anchorFailed  = "failed" // the shell could not be started
	anchorExited  = "exited" // the command ended; survivors may remain
	anchorDone    = "done"   // nothing but the anchor is left in the session
)

// anchorSpec is the whole of what the supervisor tells an anchor: where to
// run (including optional device/inode identity to eliminate pathname races),
// the declared shell text or direct argument vector, and the complete
// environment.
type anchorSpec struct {
	Dir       string   `json:"dir"`
	DirDevice uint64   `json:"dir_device,omitempty"`
	DirInode  uint64   `json:"dir_inode,omitempty"`
	Command   string   `json:"command,omitempty"`
	Argv      []string `json:"argv,omitempty"`
	Env       []string `json:"env"`
}

const (
	maxAnchorArgv = 64
	maxAnchorEnv  = 32
)

func (a anchorSpec) valid() bool {
	if !cleanAbsolute(a.Dir) || len(a.Env) > maxAnchorEnv {
		return false
	}
	hasCommand := a.Command != ""
	hasArgv := len(a.Argv) > 0
	if hasCommand == hasArgv {
		return false
	}
	if hasCommand {
		if !commandText(a.Command) {
			return false
		}
	} else {
		if len(a.Argv) > maxAnchorArgv || a.Argv[0] == "" {
			return false
		}
		if managerBinaries[strings.ToLower(filepath.Base(a.Argv[0]))] {
			return false
		}
		for _, arg := range a.Argv {
			if len(arg) > maxCommandBytes || !utf8.ValidString(arg) || strings.ContainsRune(arg, 0) {
				return false
			}
		}
	}
	for _, entry := range a.Env {
		if !plainText(entry, 8192) || !strings.Contains(entry, "=") {
			return false
		}
	}
	return true
}

// resolveAndHoldAnchorArgv resolves spec.Argv[0] (expecting the caller to
// already have fchdir'd into the verified working directory for relative
// paths), opens the resolved executable with O_NOFOLLOW|O_NONBLOCK|O_CLOEXEC,
// verifies it is a regular executable not in managerBinaries, and returns the
// canonical executable path along with the held *os.File and its os.FileInfo
// so the caller can keep the inode pinned and re-verify identity immediately
// before os.StartProcess.
func resolveAndHoldAnchorArgv(spec anchorSpec) (resolvedPath string, held *os.File, info os.FileInfo, err error) {
	prog := spec.Argv[0]
	var candidate string
	switch {
	case strings.Contains(prog, "/"):
		if filepath.IsAbs(prog) {
			if !cleanAbsolute(prog) {
				return "", nil, nil, errors.New("anchor-argv-path-invalid")
			}
			candidate = prog
		} else {
			if strings.Contains(prog, "\\") {
				return "", nil, nil, errors.New("anchor-argv-path-invalid")
			}
			cleanRel := filepath.Clean(prog)
			if cleanRel == "." || cleanRel == ".." || filepath.IsAbs(cleanRel) || strings.HasPrefix(cleanRel, ".."+string(filepath.Separator)) {
				return "", nil, nil, errors.New("anchor-argv-outside-dir")
			}
			// Walk intermediate relative directories and open the leaf via
			// held no-follow directory handles (openat + O_NOFOLLOW at every
			// component) so no Lstat-to-Open race exists on intermediate dirs.
			parts := strings.Split(cleanRel, string(filepath.Separator))
			if systemDirectories != nil {
				opened, outcome := systemDirectories.OpenRoot(context.Background(), spec.Dir)
				if outcome != platform.Found || opened == nil {
					return "", nil, nil, errors.New("anchor-argv-outside-dir")
				}
				handles := []platform.Directory{opened}
				closeHandles := func() {
					for i := len(handles) - 1; i >= 0; i-- {
						handles[i].Close()
					}
				}
				if spec.DirInode != 0 {
					dirEntry, stOutcome := opened.Stat()
					if stOutcome != platform.Found || !dirEntry.Directory || uint64(dirEntry.Device) != spec.DirDevice || dirEntry.Inode != spec.DirInode {
						closeHandles()
						return "", nil, nil, errors.New("anchor-dir-changed")
					}
				}
				cur := opened
				for i := 0; i < len(parts)-1; i++ {
					next, childOutcome := cur.OpenChild(parts[i])
					if childOutcome != platform.Found || next == nil {
						closeHandles()
						return "", nil, nil, errors.New("anchor-argv-outside-dir")
					}
					handles = append(handles, next)
					cur = next
				}
				cat, ok := cur.(platform.CatalogueDirectory)
				if !ok {
					closeHandles()
					return "", nil, nil, errors.New("anchor-argv-unopenable")
				}
				file, fOutcome := cat.OpenRegular(parts[len(parts)-1])
				closeHandles()
				if fOutcome != platform.Found || file == nil {
					return "", nil, nil, errors.New("anchor-argv-unopenable")
				}
				st, statErr := file.Stat()
				if statErr != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || st.Mode().Perm()&0002 != 0 {
					file.Close()
					return "", nil, nil, errors.New("anchor-argv-not-executable")
				}
				if managerBinaries[strings.ToLower(filepath.Base(prog))] || managerBinaries[strings.ToLower(filepath.Base(cleanRel))] {
					file.Close()
					return "", nil, nil, errors.New("anchor-argv-forbidden")
				}
				return cleanRel, file, st, nil
			}
			// Fallback on builds without SystemDirectoryReader: open leaf
			// relative to the fchdir'd directory with O_NOFOLLOW.
			fd, openErr := syscall.Open(cleanRel, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
			if openErr != nil {
				return "", nil, nil, errors.New("anchor-argv-unopenable")
			}
			file := os.NewFile(uintptr(fd), cleanRel)
			st, statErr := file.Stat()
			if statErr != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || st.Mode().Perm()&0002 != 0 {
				file.Close()
				return "", nil, nil, errors.New("anchor-argv-not-executable")
			}
			if managerBinaries[strings.ToLower(filepath.Base(prog))] || managerBinaries[strings.ToLower(filepath.Base(cleanRel))] {
				file.Close()
				return "", nil, nil, errors.New("anchor-argv-forbidden")
			}
			return cleanRel, file, st, nil
		}
	default:
		search := ""
		for _, entry := range spec.Env {
			if value, ok := strings.CutPrefix(entry, "PATH="); ok {
				search = value
			}
		}
		for _, dir := range strings.Split(search, ":") {
			if !cleanAbsolute(dir) {
				continue
			}
			probe := filepath.Join(dir, prog)
			st, statErr := os.Stat(probe)
			if statErr == nil && st.Mode().IsRegular() && st.Mode().Perm()&0111 != 0 {
				candidate = probe
				break
			}
		}
		if candidate == "" {
			return "", nil, nil, errors.New("anchor-argv-not-found")
		}
	}
	resolved, err := filepath.EvalSymlinks(candidate)
	if err != nil || !cleanAbsolute(resolved) {
		return "", nil, nil, errors.New("anchor-argv-unresolved")
	}
	if managerBinaries[strings.ToLower(filepath.Base(prog))] || managerBinaries[strings.ToLower(filepath.Base(resolved))] {
		return "", nil, nil, errors.New("anchor-argv-forbidden")
	}
	fd, err := syscall.Open(resolved, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return "", nil, nil, errors.New("anchor-argv-unopenable")
	}
	file := os.NewFile(uintptr(fd), resolved)
	st, statErr := file.Stat()
	if statErr != nil || !st.Mode().IsRegular() || st.Mode().Perm()&0111 == 0 || st.Mode().Perm()&0002 != 0 {
		file.Close()
		return "", nil, nil, errors.New("anchor-argv-not-executable")
	}
	return resolved, file, st, nil
}

func resolveAnchorArgv(spec anchorSpec) (string, error) {
	resolved, held, _, err := resolveAndHoldAnchorArgv(spec)
	if held != nil {
		held.Close()
	}
	return resolved, err
}

// anchorHost is what the anchor does to the system. Tests replace it.
type anchorHost struct {
	// start runs the command and returns a function that waits for its end.
	start func(spec anchorSpec) (wait func(), err error)
	// others lists the session's processes besides the anchor itself.
	others func() (pids []int, known bool)
	sleep  func()
}

// anchorRun is the anchor's whole behaviour after its checks. The command's
// exit and the session's end are reported separately and in that order: a
// command that failed while its children live on is visible as exited, and
// the anchor still holds the session for the supervisor's cleanup. Done is
// reported only on a complete, empty enumeration.
func anchorRun(spec anchorSpec, emit func(string), host anchorHost) {
	wait, err := host.start(spec)
	if err != nil {
		emit(anchorFailed)
	} else {
		emit(anchorSpawned)
		wait()
		emit(anchorExited)
	}
	for {
		if pids, known := host.others(); known && len(pids) == 0 {
			emit(anchorDone)
			return
		}
		host.sleep()
	}
}

// sealDescriptors marks the anchor's own descriptors close-on-exec. They
// arrive inherited, so without the flag, and a spawn passes on every
// unflagged descriptor beyond the three it sets. The command and its
// descendants must not hold the status pipe: its end is how the supervisor
// learns that the anchor is gone.
func sealDescriptors(descriptors ...int) {
	for _, descriptor := range descriptors {
		syscall.CloseOnExec(descriptor)
	}
}

// AnchorMain is the anchor role's entry. It returns the exit status. It
// refuses, executing nothing, unless it leads its own session, both pipes
// are pipes, its parent is this same executable and exactly one valid
// command line arrives.
func AnchorMain() int {
	const refused = 2
	self := os.Getpid()
	if sid, err := platform.SessionOf(0); err != nil || sid != self {
		return refused
	}
	// The descriptors are examined before anything takes hold of them.
	for _, descriptor := range []int{0, 3} {
		var stat syscall.Stat_t
		if syscall.Fstat(descriptor, &stat) != nil || stat.Mode&syscall.S_IFMT != syscall.S_IFIFO {
			return refused
		}
	}
	sealDescriptors(0, 3)
	spec, status := os.NewFile(0, "spec"), os.NewFile(3, "status")
	peers, _ := platform.SystemPeerInspector()
	if peers == nil {
		return refused
	}
	own, ownOutcome := peers.Executable(self)
	parent, parentOutcome := peers.Executable(os.Getppid())
	if ownOutcome != platform.Found || parentOutcome != platform.Found || len(own) == 0 || !bytes.Equal(own, parent) {
		return refused
	}
	line, err := bufio.NewReader(io.LimitReader(spec, maxAnchorSpec+1)).ReadBytes('\n')
	if err != nil || len(line) > maxAnchorSpec {
		// No complete line: the supervisor withdrew or is gone.
		return refused
	}
	var request anchorSpec
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&request) != nil || !request.valid() {
		return refused
	}
	// The anchor is ended by its own finding only. Handlers, unlike ignored
	// signals, are not inherited by the command.
	signals := make(chan os.Signal, 8)
	signal.Notify(signals, syscall.SIGTERM, syscall.SIGINT, syscall.SIGHUP)
	go func() {
		for range signals {
		}
	}()
	native := systemSessionNative(peers, nil, os.Getuid())
	anchorRun(request, func(event string) { status.Write([]byte(event + "\n")) }, anchorHost{
		start: func(spec anchorSpec) (func(), error) {
			null, err := os.OpenFile(os.DevNull, os.O_RDWR, 0)
			if err != nil {
				return nil, err
			}
			defer null.Close()
			// Open the working directory without following symlinks, verify
			// its device/inode identity against what the supervisor checked,
			// and fchdir into the held descriptor so the child inherits that
			// exact directory inode without a pathname replacement window.
			dirFD, err := syscall.Open(spec.Dir, syscall.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW|syscall.O_CLOEXEC, 0)
			if err != nil {
				return nil, err
			}
			defer syscall.Close(dirFD)
			var dirStat syscall.Stat_t
			if err := syscall.Fstat(dirFD, &dirStat); err != nil || dirStat.Mode&syscall.S_IFMT != syscall.S_IFDIR {
				return nil, errors.New("anchor-dir-invalid")
			}
			if spec.DirInode == 0 || uint64(dirStat.Dev) != spec.DirDevice || dirStat.Ino != spec.DirInode {
				return nil, errors.New("anchor-dir-changed")
			}
			if err := syscall.Fchdir(dirFD); err != nil {
				return nil, err
			}
			defer func() { _ = syscall.Chdir("/") }()
			var exe string
			var argv []string
			var heldExe *os.File
			var exeInfo os.FileInfo
			if len(spec.Argv) > 0 {
				exe, heldExe, exeInfo, err = resolveAndHoldAnchorArgv(spec)
				if err != nil {
					return nil, err
				}
				defer heldExe.Close()
				// Re-verify the path still names the exact held file object
				// immediately before exec (while heldExe pins the inode).
				nowInfo, lstatErr := os.Lstat(exe)
				if lstatErr != nil || !os.SameFile(exeInfo, nowInfo) || nowInfo.Size() != exeInfo.Size() || !nowInfo.ModTime().Equal(exeInfo.ModTime()) {
					return nil, errors.New("anchor-argv-changed")
				}
				argv = spec.Argv
			} else {
				exe = anchorShell
				argv = []string{anchorShell, "-c", spec.Command}
			}
			process, err := os.StartProcess(exe, argv, &os.ProcAttr{
				Dir: "", Env: spec.Env, Files: []*os.File{null, null, null},
			})
			if err != nil {
				return nil, err
			}
			return func() { process.Wait() }, nil
		},
		others: func() ([]int, bool) {
			members, known := native.members(self)
			others := []int{}
			for _, pid := range members {
				if pid != self {
					others = append(others, pid)
				}
			}
			return others, known
		},
		sleep: func() { time.Sleep(100 * time.Millisecond) },
	})
	return 0
}
