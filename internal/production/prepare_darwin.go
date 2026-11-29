//go:build darwin && cgo

package production

/*
#include <errno.h>
#include <stdio.h>
#include <stdlib.h>
#include <spawn.h>
#include <fcntl.h>
#include <unistd.h>
#include <sys/acl.h>
#include <sys/kauth.h>
#include <string.h>

static int aid_release_rename_exclusive(int source, const char *stage, int parent, const char *output) {
	if (renameatx_np(source, stage, parent, output, RENAME_EXCL) == 0) return 0;
	return errno;
}
// Fail closed on ACL retrieval errors. Darwin represents an empty valid ACL
// by EINVAL for its first entry. No permission-grant interpretation is needed.
static int aid_release_empty_acl(int fd) {
	acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
	// On an existing held descriptor ENOENT denotes no extended ACL. All
	// other retrieval errors refuse; pathname disappearance is not involved.
	if (!acl) return errno == ENOENT;
	acl_entry_t entry;
	errno = 0;
	int result = acl_get_entry(acl, ACL_FIRST_ENTRY, &entry);
	int empty = result == -1 && errno == EINVAL;
	acl_free(acl);
	return empty;
}
// Consume only the SDK's native external representation, never opaque acl_t
// storage. Exact equality rejects reserved bits and deferred inheritance too.
static int aid_release_safe_ancestor_acl_bytes(const void *bytes, size_t size) {
	if (!bytes || size < KAUTH_FILESEC_SIZE(0) || size > KAUTH_FILESEC_SIZE(1)) return 0;
	struct kauth_filesec fsec = {0};
	// memcpy keeps even an unaligned caller buffer safe to inspect.
	memcpy(&fsec, bytes, size);
	if (fsec.fsec_magic != KAUTH_FILESEC_MAGIC || fsec.fsec_flags != 0 ||
	    fsec.fsec_entrycount > 1 || size != KAUTH_FILESEC_SIZE(fsec.fsec_entrycount)) return 0;
	if (fsec.fsec_entrycount == 0) return 1;
	// The qualifier is a native UUID, validated by acl_valid before export.
	// Any principal is safe here: this exact entry can only deny deletion.
	return fsec.fsec_ace[0].ace_flags == KAUTH_ACE_DENY &&
	       fsec.fsec_ace[0].ace_rights == ACL_DELETE;
}
static int aid_release_safe_ancestor_acl(int fd) {
	acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
	if (!acl) return errno == ENOENT;
	int safe = 0;
	if (acl_valid(acl) == 0) {
		ssize_t size = acl_size(acl);
		// Bound before copy into fixed aligned storage. Larger ACLs cannot
		// meet the zero-or-one-entry contract and need no allocation.
		if (size == KAUTH_FILESEC_SIZE(0) || size == KAUTH_FILESEC_SIZE(1)) {
			struct kauth_filesec fsec = {0};
			if (acl_copy_ext_native(&fsec, acl, size) == size)
				safe = aid_release_safe_ancestor_acl_bytes(&fsec, size);
		}
	}
	acl_free(acl);
	return safe;
}
// Strip any extended ACL (including inherited ALLOW entries) from a newly
// created AID-owned private staging directory or executable.
static int aid_release_clear_acl(int fd) {
	acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
	if (!acl) return errno == ENOENT ? 0 : (errno ? errno : EIO);
	acl_entry_t entry;
	errno = 0;
	int r = acl_get_entry(acl, ACL_FIRST_ENTRY, &entry);
	int already_empty = (r == -1 && errno == EINVAL);
	acl_free(acl);
	if (already_empty) return 0;
	acl_t empty = acl_init(0);
	if (!empty) return errno ? errno : ENOMEM;
	int res = acl_set_fd_np(fd, empty, ACL_TYPE_EXTENDED);
	int saved = errno;
	acl_free(empty);
	if (res == 0) return 0;
	return saved ? saved : EIO;
}
static int aid_release_open_directory(int fd, const char *name) {
	return openat(fd, name, O_RDONLY | O_DIRECTORY | O_NOFOLLOW | O_NONBLOCK | O_CLOEXEC);
}
static int aid_release_open(int directory, const char *name) {
	return openat(directory, name, O_RDONLY | O_NOFOLLOW | O_NONBLOCK);
}
static int aid_release_remove_directory(int directory, const char *name) {
	if (unlinkat(directory, name, AT_REMOVEDIR) == 0) return 0;
	return errno;
}
static int aid_release_unlink_file(int directory, const char *name) {
	if (unlinkat(directory, name, 0) == 0) return 0;
	return errno;
}

// Darwin's /dev/fd directory nodes cannot be traversed or used as cwd.
// fchdir in the spawn actions is the native supported descriptor boundary.
static int aid_release_spawn(int directory, const char *binary, char *const argv[], char *const env[], int out, int errout, pid_t *pid) {
	posix_spawn_file_actions_t actions;
	int err = posix_spawn_file_actions_init(&actions);
	if (err) return err;
	// The _np symbol supports the minimum macOS 15 target. Its replacement
	// without _np is macOS 26+, so do not raise the installed OS requirement.
#pragma clang diagnostic push
#pragma clang diagnostic ignored "-Wdeprecated-declarations"
	if (!(err = posix_spawn_file_actions_addfchdir_np(&actions, directory)) &&
	    !(err = posix_spawn_file_actions_addopen(&actions, 0, "/dev/null", O_RDONLY, 0)) &&
	    !(err = posix_spawn_file_actions_adddup2(&actions, out, 1)) &&
	    !(err = posix_spawn_file_actions_adddup2(&actions, errout, 2))) {
		err = posix_spawn(pid, binary, &actions, NULL, argv, env);
	}
#pragma clang diagnostic pop
	posix_spawn_file_actions_destroy(&actions);
	return err;
}
*/
import "C"

import (
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/jochenrieger/aid/internal/state"
)

// This route never consults TMPDIR, getconf or a caller-selected cache base.
// Each component is opened relative to its held predecessor without links.
// After proof, no unprivileged current-UID rename can replace its ancestry.
func nativeProtectedTempBase(ctx context.Context, uid int) (string, error) {
	if ctx.Err() != nil {
		return "", ctx.Err()
	}
	root, err := os.OpenFile("/", os.O_RDONLY|syscall.O_DIRECTORY|syscall.O_NOFOLLOW, 0)
	if err != nil {
		return "", refusal("platform temporary ancestry unavailable")
	}
	defer root.Close()
	current := root
	var proof []temporaryDirectoryProof
	for i, name := range []string{"", "private", "tmp"} {
		if i > 0 {
			leaf := C.CString(name)
			fd := C.aid_release_open_directory(C.int(current.Fd()), leaf)
			C.free(unsafe.Pointer(leaf))
			runtime.KeepAlive(current)
			if fd < 0 {
				return "", refusal("platform temporary ancestry unavailable")
			}
			current = os.NewFile(uintptr(fd), name)
			defer current.Close()
		}
		info, err := current.Stat()
		if err != nil {
			return "", refusal("platform temporary ancestry unavailable")
		}
		ownerUID, ok := owner(info)
		if !ok {
			return "", refusal("platform temporary owner unavailable")
		}
		proof = append(proof, temporaryDirectoryProof{ownerUID, info.Mode(), nativeDirectoryHasNoACL(current)})
		runtime.KeepAlive(current)
		// Validate each ancestor before following the next component. The full
		// proof below additionally binds non-root real/effective credentials.
		mode := os.ModeDir | 0755
		if i == 2 {
			mode = os.ModeDir | os.ModeSticky | 0777
		}
		if ownerUID != 0 || info.Mode() != mode {
			return "", refusal("platform temporary ancestry is not protected")
		}
	}
	if err := validateProtectedTemporaryProof(uid, os.Getuid(), os.Geteuid(), proof); err != nil {
		return "", err
	}
	return "/private/tmp", nil
}

// Only a literal single component is accepted by the caller. The retained
// parent descriptor, not a reconstructed absolute name, supplies its authority.
func nativeOpenReleaseDirectory(parent *os.File, name string) (*os.File, error) {
	leaf := C.CString(name)
	defer C.free(unsafe.Pointer(leaf))
	fd := C.aid_release_open_directory(C.int(parent.Fd()), leaf)
	runtime.KeepAlive(parent)
	if fd < 0 {
		return nil, errors.New("native no-follow directory open failed")
	}
	return os.NewFile(uintptr(fd), name), nil
}

// The descriptor ACL API applies to both regular payload files and directories.
// Conservatively reject every nonempty ACL, including deny-only entries.
func nativeDirectoryHasNoACL(file *os.File) bool {
	empty := C.aid_release_empty_acl(C.int(file.Fd())) == 1
	runtime.KeepAlive(file)
	return empty
}

func nativeHasNoAllowACL(file *os.File) bool {
	return state.NoACLGrants(file)
}

func nativeClearACL(file *os.File) error {
	if file == nil {
		return errors.New("nil file descriptor")
	}
	code := C.aid_release_clear_acl(C.int(file.Fd()))
	runtime.KeepAlive(file)
	if code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

// Existing export ancestors and creation parents alone may carry one exact,
// non-inheriting DENY DELETE. Children, inputs and runtime stay strictly empty.
func nativeDirectoryHasSafeAncestorACL(file *os.File) bool {
	safe := C.aid_release_safe_ancestor_acl(C.int(file.Fd())) == 1
	runtime.KeepAlive(file)
	return safe
}

// The bounded classifier is also exercised with malformed in-memory encodings;
// it neither imports an ACL nor writes one to a filesystem object.
func nativeSafeAncestorACLRepresentation(data []byte) bool {
	if len(data) == 0 {
		return false
	}
	safe := C.aid_release_safe_ancestor_acl_bytes(unsafe.Pointer(&data[0]), C.size_t(len(data))) == 1
	runtime.KeepAlive(data)
	return safe
}

func nativeExportSupported() bool { return true }

// RENAME_EXCL is atomic even if an empty destination appears after preflight.
// Production publication uses the held wrapper as source and "bundle" as its
// single component. The destination is one component in the held output parent.
// Source lookup is named, not conditional on a previously observed inode.
func exclusiveRename(parent *os.File, stage, output string) error {
	return exclusiveRenameFrom(parent, stage, parent, output)
}

func exclusiveRenameFrom(source *os.File, stage string, parent *os.File, output string) error {
	from, to := C.CString(stage), C.CString(output)
	defer C.free(unsafe.Pointer(from))
	defer C.free(unsafe.Pointer(to))
	code := C.aid_release_rename_exclusive(C.int(source.Fd()), from, C.int(parent.Fd()), to)
	runtime.KeepAlive(source)
	runtime.KeepAlive(parent)
	if code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

func removeStageDirectory(parent *os.File, name string) error {
	leaf := C.CString(name)
	defer C.free(unsafe.Pointer(leaf))
	code := C.aid_release_remove_directory(C.int(parent.Fd()), leaf)
	runtime.KeepAlive(parent)
	if code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

func removeStageFile(parent *os.File, name string) error {
	leaf := C.CString(name)
	defer C.free(unsafe.Pointer(leaf))
	code := C.aid_release_unlink_file(C.int(parent.Fd()), leaf)
	runtime.KeepAlive(parent)
	if code != 0 {
		return syscall.Errno(code)
	}
	return nil
}

// Only the fixed, already-verified release metadata binaries use this
// route. Build output uses a separate inherited regular-file descriptor.
func runDirectoryCommand(ctx context.Context, c Command) Result {
	fail := func() Result {
		return Result{Code: -1, Err: errors.New("anchored release probe failed or exceeded its bound")}
	}
	name := filepath.Base(c.Binary)
	if c.Directory == nil || c.Executable == nil || len(c.ExtraFiles) != 0 || (name != "aid" && name != "dashboard" && name != "aid-control" && name != "agent-artifacts") || len(c.Args) != 1 || (c.Args[0] != "version" && c.Args[0] != "provenance" && c.Args[0] != "capabilities") || (name == "agent-artifacts" && c.Args[0] != "version") {
		return fail()
	}
	if c.Timeout <= 0 {
		c.Timeout = probeTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, c.Timeout)
	defer cancel()
	if ctx.Err() != nil {
		return fail()
	}
	// Observe the single component in the held binary directory. Previously
	// observed replacement is refused, and no ancestor pathname is resolved by
	// the child. Spawn still looks up that name after this check; it is not
	// descriptor execution and assumes stable contributor-private names.
	checkName := C.CString(name)
	defer C.free(unsafe.Pointer(checkName))
	fd := C.aid_release_open(C.int(c.Directory.Fd()), checkName)
	if fd < 0 {
		return fail()
	}
	check := os.NewFile(uintptr(fd), name)
	got, err := check.Stat()
	expected, expectedErr := c.Executable.Stat()
	check.Close()
	if err != nil || expectedErr != nil || !os.SameFile(got, expected) {
		return fail()
	}
	outR, outW, err := os.Pipe()
	if err != nil {
		return fail()
	}
	defer outR.Close()
	errR, errW, err := os.Pipe()
	if err != nil {
		outW.Close()
		return fail()
	}
	defer errR.Close()
	argv := []*C.char{C.CString("./" + name), C.CString(c.Args[0]), nil}
	for _, p := range argv[:2] {
		defer C.free(unsafe.Pointer(p))
	}
	env := make([]*C.char, 0, len(c.Env)+1)
	for _, value := range c.Env {
		if strings.ContainsRune(value, 0) {
			outW.Close()
			errW.Close()
			return fail()
		}
		p := C.CString(value)
		defer C.free(unsafe.Pointer(p))
		env = append(env, p)
	}
	env = append(env, nil)
	var pid C.pid_t
	code := C.aid_release_spawn(C.int(c.Directory.Fd()), argv[0], &argv[0], &env[0], C.int(outW.Fd()), C.int(errW.Fd()), &pid)
	runtime.KeepAlive(c.Directory)
	runtime.KeepAlive(c.Executable)
	outW.Close()
	errW.Close()
	if code != 0 {
		return fail()
	}
	process, err := os.FindProcess(int(pid))
	if err != nil {
		return fail()
	}
	type capture struct {
		data string
		bad  bool
	}
	read := func(f *os.File, limit int, answer chan<- capture) {
		b, e := io.ReadAll(io.LimitReader(f, int64(limit)+1))
		bad := e != nil || len(b) > limit
		if len(b) > limit {
			b = b[:limit]
		}
		if bad {
			_ = process.Kill()
		}
		answer <- capture{string(b), bad}
	}
	limit := c.StdoutLimit
	if limit <= 0 {
		limit = ProbeLimit
	}
	out, errout := make(chan capture, 1), make(chan capture, 1)
	go read(outR, limit, out)
	go read(errR, ProbeLimit, errout)
	type waited struct {
		state *os.ProcessState
		err   error
	}
	done := make(chan waited, 1)
	go func() { state, err := process.Wait(); done <- waited{state, err} }()
	var completion waited
	cancelled := false
	select {
	case completion = <-done:
	case <-ctx.Done():
		cancelled = true
		_ = process.Kill()
		completion = <-done
	}
	// Descendants cannot keep capture pipes open indefinitely after this owned
	// child exits. Match the existing exec.Cmd WaitDelay bound.
	timer := time.AfterFunc(time.Second, func() { outR.Close(); errR.Close() })
	defer timer.Stop()
	a, b := <-out, <-errout
	result := Result{Code: -1, Stdout: a.data, Stderr: b.data}
	if completion.state != nil {
		result.Code = completion.state.ExitCode()
	}
	if cancelled || completion.err != nil || a.bad || b.bad {
		result.Err = errors.New("anchored release probe failed or exceeded its bound")
	}
	return result
}
