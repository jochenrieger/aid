//go:build darwin && cgo

package platform

/*
#cgo LDFLAGS: -lbsm
#include <bsm/libbsm.h>
#include <dlfcn.h>
#include <errno.h>
#include <libproc.h>
#include <mach/mach.h>
#include <netinet/in.h>
#include <signal.h>
#include <stddef.h>
#include <stdint.h>
#include <string.h>
#include <sys/proc.h>
#include <sys/proc_info.h>
#include <sys/socket.h>
#include <sys/sysctl.h>
#include <sys/vnode.h>
#include <unistd.h>

// Mirror of struct proc_uniqidentifierinfo, which the public SDK header
// omits. Source: Apple XNU bsd/sys/proc_info_private.h, flavor
// PROC_PIDUNIQIDENTIFIERINFO (17); Apple marks the structure as API and
// asserts its size of 56 bytes. Only p_uniqueid and p_idversion are used.
typedef struct {
	uint8_t p_uuid[16];
	uint64_t p_uniqueid;
	uint64_t p_puniqueid;
	int32_t p_idversion;
	int32_t p_orig_ppidversion;
	uint64_t p_reserve2;
	uint64_t p_reserve3;
} aid_uniqidentifierinfo;

#define AID_PIDUNIQIDENTIFIERINFO 17
#ifdef PROC_PIDUNIQIDENTIFIERINFO
_Static_assert(PROC_PIDUNIQIDENTIFIERINFO == AID_PIDUNIQIDENTIFIERINFO, "unique identifier flavor");
#endif
_Static_assert(sizeof(aid_uniqidentifierinfo) == 56, "unique identifier size");
_Static_assert(offsetof(aid_uniqidentifierinfo, p_uniqueid) == 16, "unique identifier offset");
_Static_assert(offsetof(aid_uniqidentifierinfo, p_idversion) == 32, "PID version offset");
_Static_assert(sizeof(audit_token_t) == 8 * sizeof(unsigned int), "audit token size");

enum { AID_EXT_ABI = -1 };

// Every function returns 0, an errno value or AID_EXT_ABI. ESRCH is passed
// on only when the kernel reported it; an answer without an error becomes
// EIO, never "no such process".

static int aid_ext_unique(int pid, int32_t *version, uint64_t *unique) {
	aid_uniqidentifierinfo info;
	memset(&info, 0, sizeof info);
	errno = 0;
	int n = proc_pidinfo(pid, AID_PIDUNIQIDENTIFIERINFO, 0, &info, (int)sizeof info);
	if (n != (int)sizeof info) return n > 0 ? AID_EXT_ABI : (errno ? errno : EIO);
	*version = info.p_idversion;
	*unique = info.p_uniqueid;
	return 0;
}

// aid_ext_token fills the two fields the kernel reads from a target token.
// Apple XNU bsd/kern/kern_prot.c proc_calc_audit_token stores the PID in
// val[5] and the PID version in val[7]; bsd/kern/kern_proc.c
// proc_find_audit_token looks the PID up and compares val[7] with its
// current PID version. Callers check the result with libbsm's accessors.
static void aid_ext_token(int pid, int32_t version, audit_token_t *token) {
	memset(token, 0, sizeof *token);
	token->val[5] = (unsigned int)pid;
	token->val[7] = (unsigned int)version;
}

static int aid_ext_token_checked(int pid, int32_t version, audit_token_t *token) {
	aid_ext_token(pid, version, token);
	if (audit_token_to_pid(*token) != pid || audit_token_to_pidversion(*token) != version) return AID_EXT_ABI;
	return 0;
}

// aid_ext_probe checks this process only: the mirrored structure reads in
// full, and the kernel's own audit token for this task carries the same PID
// and PID version, in the same fields, as a token built here.
static int aid_ext_probe(void) {
	int pid = getpid();
	int32_t version = 0;
	uint64_t unique = 0;
	int code = aid_ext_unique(pid, &version, &unique);
	if (code != 0) return code;
	if (unique == 0) return AID_EXT_ABI;
	audit_token_t own;
	memset(&own, 0, sizeof own);
	mach_msg_type_number_t count = TASK_AUDIT_TOKEN_COUNT;
	if (task_info(mach_task_self(), TASK_AUDIT_TOKEN, (task_info_t)&own, &count) != KERN_SUCCESS || count != TASK_AUDIT_TOKEN_COUNT) return EIO;
	if (audit_token_to_pid(own) != pid || audit_token_to_pidversion(own) != version) return AID_EXT_ABI;
	audit_token_t built;
	code = aid_ext_token_checked(pid, version, &built);
	if (code != 0) return code;
	if (own.val[5] != built.val[5] || own.val[7] != built.val[7]) return AID_EXT_ABI;
	return 0;
}

// The symbol is resolved at run time so that a system without it disables
// external Stop instead of failing to load the program.
static void *aid_ext_signal_symbol(void) {
	return dlsym(RTLD_DEFAULT, "proc_signal_with_audittoken");
}

typedef int (*aid_ext_signal_fn)(audit_token_t *, int);

static int aid_ext_signal(void *fn, int pid, int32_t version, int kill) {
	if (fn == NULL) return ENOTSUP;
	if (pid <= 1) return EINVAL;
	audit_token_t token;
	int code = aid_ext_token_checked(pid, version, &token);
	if (code != 0) return code;
	// The wrapper returns 0 or the errno value of the kernel call.
	return ((aid_ext_signal_fn)fn)(&token, kill ? SIGKILL : SIGTERM);
}

// aid_ext_cwd reads the working directory's path and file identity. A
// process without a readable directory is EIO, not ESRCH.
static int aid_ext_cwd(int pid, char *out, int cap, int *len, uint32_t *device, uint64_t *inode) {
	struct proc_vnodepathinfo info;
	memset(&info, 0, sizeof info);
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &info, (int)sizeof info);
	if (n != (int)sizeof info) return n > 0 ? AID_EXT_ABI : (errno ? errno : EIO);
	size_t l = strnlen(info.pvi_cdir.vip_path, sizeof info.pvi_cdir.vip_path);
	if (l == 0 || l == sizeof info.pvi_cdir.vip_path) return EIO;
	if (info.pvi_cdir.vip_vi.vi_type != VDIR || info.pvi_cdir.vip_vi.vi_stat.vst_ino == 0) return EIO;
	if (l > (size_t)cap) return AID_EXT_ABI;
	memcpy(out, info.pvi_cdir.vip_path, l);
	*len = (int)l;
	*device = info.pvi_cdir.vip_vi.vi_stat.vst_dev;
	*inode = info.pvi_cdir.vip_vi.vi_stat.vst_ino;
	return 0;
}

// The external process table and listener reads repeat the collector's
// reads (inspector_darwin.go) with the same rows and answers, but each
// function makes at most one kernel call, so the Go loops around them can
// check the caller's context before every call. Rows mirror aid_process and
// aid_listener and are checked against kernelProcess and kernelListener.
typedef struct {
	int32_t pid;
	int32_t ppid;
	uint32_t uid;
	int32_t usec;
	int64_t sec;
	char command[MAXCOMLEN + 1];
	uint8_t state;
} aid_ext_process;

typedef struct {
	int32_t family;
	int32_t port;
	uint8_t mapped;
	uint8_t address[16];
} aid_ext_listener;

enum {
	AID_EXT_PROCESS_STATE_OFFSET = offsetof(aid_ext_process, state),
	AID_EXT_SOCKET_NONE = 0,     // not a TCP listener now
	AID_EXT_SOCKET_LISTENER = 1, // *out holds the listener
	AID_EXT_SOCKET_FAILED = 2,   // unexpected socket read failure
};

// One sysctl call. ENOMEM asks for a larger table.
static int aid_ext_processes(void *table, size_t table_len, aid_ext_process *out, int cap, int *count) {
	int mib[3] = {CTL_KERN, KERN_PROC, KERN_PROC_ALL};
	size_t len = table_len;
	if (sysctl(mib, 3, table, &len, NULL, 0) != 0) return errno;
	if (len % sizeof(struct kinfo_proc) != 0) return AID_EXT_ABI;
	size_t rows = len / sizeof(struct kinfo_proc);
	if (rows > (size_t)cap) return ENOMEM;
	for (size_t i = 0; i < rows; i++) {
		struct kinfo_proc row;
		memcpy(&row, (const char *)table + i * sizeof row, sizeof row);
		aid_ext_process *p = &out[i];
		memset(p, 0, sizeof *p);
		p->pid = row.kp_proc.p_pid;
		p->ppid = row.kp_eproc.e_ppid;
		p->uid = row.kp_eproc.e_ucred.cr_uid;
		p->sec = (int64_t)row.kp_proc.p_starttime.tv_sec;
		p->usec = (int32_t)row.kp_proc.p_starttime.tv_usec;
		p->state = (uint8_t)row.kp_proc.p_stat;
		memcpy(p->command, row.kp_proc.p_comm, strnlen(row.kp_proc.p_comm, MAXCOMLEN));
	}
	*count = (int)rows;
	return 0;
}

// One descriptor list call. A length equal to fds_len may be truncated.
static int aid_ext_fds(int pid, void *fds, int fds_len, int *len) {
	*len = 0;
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, fds_len);
	if (n <= 0) return errno;
	if (n % (int)sizeof(struct proc_fdinfo) != 0) return AID_EXT_ABI;
	*len = n;
	return 0;
}

// aid_ext_socket examines entry i of a descriptor list with at most one
// kernel call.
static int aid_ext_socket(int pid, const void *fds, int i, aid_ext_listener *out, int *state) {
	*state = AID_EXT_SOCKET_NONE;
	struct proc_fdinfo fd;
	memcpy(&fd, (const char *)fds + (size_t)i * sizeof fd, sizeof fd);
	if (fd.proc_fdtype != PROX_FDTYPE_SOCKET) return 0;
	struct socket_fdinfo info;
	errno = 0;
	int r = proc_pidfdinfo(pid, fd.proc_fd, PROC_PIDFDSOCKETINFO, &info, sizeof info);
	if (r != (int)sizeof info) {
		if (r > 0) return AID_EXT_ABI;
		// Closed, or closed and reused for another kind of file, since the
		// list was read: it is not a listening socket now.
		if (errno == EBADF || errno == ENOTSOCK) return 0;
		if (errno == ESRCH) return ESRCH;
		*state = AID_EXT_SOCKET_FAILED;
		return 0;
	}
	if (info.psi.soi_kind != SOCKINFO_TCP) return 0;
	const struct tcp_sockinfo *tcp = &info.psi.soi_proto.pri_tcp;
	if (tcp->tcpsi_state != TSI_S_LISTEN) return 0;
	if (info.psi.soi_family != AF_INET && info.psi.soi_family != AF_INET6) {
		*state = AID_EXT_SOCKET_FAILED;
		return 0;
	}
	memset(out, 0, sizeof *out);
	out->port = ntohs((uint16_t)tcp->tcpsi_ini.insi_lport);
	if (info.psi.soi_family == AF_INET) {
		out->family = 4;
		memcpy(out->address + 12, &tcp->tcpsi_ini.insi_laddr.ina_46.i46a_addr4, 4);
	} else {
		out->family = 6;
		memcpy(out->address, &tcp->tcpsi_ini.insi_laddr.ina_6, 16);
		uint8_t v = tcp->tcpsi_ini.insi_vflag;
		out->mapped = (v & INI_IPV4) != 0 && (v & INI_IPV6) == 0;
	}
	*state = AID_EXT_SOCKET_LISTENER;
	return 0;
}
*/
import "C"

import (
	"context"
	"syscall"
	"unsafe"
)

// darwinExternal owns its buffers, which no collection shares, and pairs
// context-aware table and listener reads with the identity reads and the
// identity-bound signal. Its bounds are the collector's: process table
// maxTable bytes, descriptor list maxFDs bytes, maxRows listeners per
// process.
type darwinExternal struct {
	signalFn unsafe.Pointer // proc_signal_with_audittoken in libsystem_kernel
	path     [C.MAXPATHLEN]byte
	table    []byte
	rows     []kernelProcess
	fds      []byte
}

func externalLayoutCompatible() bool {
	return unsafe.Sizeof(kernelProcess{}) == uintptr(C.sizeof_aid_ext_process) &&
		unsafe.Offsetof(kernelProcess{}.State) == uintptr(C.AID_EXT_PROCESS_STATE_OFFSET) &&
		int(darwinStateZombie) == int(C.SZOMB) &&
		unsafe.Sizeof(kernelListener{}) == uintptr(C.sizeof_aid_ext_listener)
}

func newExternalNative() (externalNative, string) {
	// identityOf and executableOf are the collector's reads; its layout
	// check covers them.
	if !bridgeLayoutCompatible() || !externalLayoutCompatible() {
		return nil, "native-bridge-layout-mismatch"
	}
	fn := C.aid_ext_signal_symbol()
	if fn == nil {
		return nil, "external-signal-unavailable"
	}
	if C.aid_ext_probe() != 0 {
		return nil, "external-identity-unavailable"
	}
	return &darwinExternal{signalFn: fn, table: make([]byte, initialTable), fds: make([]byte, initialFDs)}, ""
}

func externalOutcome(code C.int) Outcome {
	switch {
	case code == 0:
		return Found
	case code == C.AID_EXT_ABI:
		return Incompatible
	}
	switch syscall.Errno(code) {
	case syscall.ESRCH:
		return Gone
	case syscall.EPERM, syscall.EACCES:
		return Denied
	}
	return Failed
}

func (d *darwinExternal) uniqueID(pid int) (int32, uint64, Outcome) {
	var version C.int32_t
	var unique C.uint64_t
	code := C.aid_ext_unique(C.int(pid), &version, &unique)
	if code != 0 {
		return 0, 0, externalOutcome(code)
	}
	return int32(version), uint64(unique), Found
}

func (d *darwinExternal) identity(pid int) (RawIdentity, Outcome) { return identityOf(pid) }
func (d *darwinExternal) executable(pid int) ([]byte, Outcome)    { return executableOf(pid) }

// processes reads the whole process table, growing the buffer up to
// maxTable. Each attempt is one kernel call.
func (d *darwinExternal) processes(ctx context.Context) ([]RawProcess, Outcome) {
	for {
		if ctx.Err() != nil {
			return nil, Failed
		}
		capacity := len(d.table) / int(C.sizeof_struct_kinfo_proc)
		if cap(d.rows) < capacity {
			d.rows = make([]kernelProcess, capacity)
		}
		d.rows = d.rows[:capacity]
		var count C.int
		code := C.aid_ext_processes(unsafe.Pointer(&d.table[0]), C.size_t(len(d.table)), (*C.aid_ext_process)(unsafe.Pointer(&d.rows[0])), C.int(capacity), &count)
		if syscall.Errno(code) == syscall.ENOMEM {
			if len(d.table) >= maxTable {
				return nil, Limited
			}
			d.table = make([]byte, 2*len(d.table))
			continue
		}
		if code != 0 {
			return nil, externalOutcome(code)
		}
		out := make([]RawProcess, 0, int(count))
		for _, row := range d.rows[:int(count)] {
			out = append(out, row.raw())
		}
		return out, Found
	}
}

// listeners reads the TCP listeners of pid: one call for the descriptor
// list, growing it up to maxFDs, then one call per socket descriptor.
func (d *darwinExternal) listeners(ctx context.Context, pid int) ([]RawListener, Outcome) {
	for {
		if ctx.Err() != nil {
			return nil, Failed
		}
		var length C.int
		code := C.aid_ext_fds(C.int(pid), unsafe.Pointer(&d.fds[0]), C.int(len(d.fds)), &length)
		if code != 0 {
			return nil, externalOutcome(code)
		}
		if int(length) >= len(d.fds) {
			if len(d.fds) >= maxFDs {
				return nil, Limited
			}
			d.fds = make([]byte, 2*len(d.fds))
			continue
		}
		result := Found
		var out []RawListener
		rows, full, failed := 0, false, false
		for i := 0; i < int(length)/int(C.sizeof_struct_proc_fdinfo); i++ {
			if ctx.Err() != nil {
				return nil, Failed
			}
			var row kernelListener
			var state C.int
			code := C.aid_ext_socket(C.int(pid), unsafe.Pointer(&d.fds[0]), C.int(i), (*C.aid_ext_listener)(unsafe.Pointer(&row)), &state)
			if code != 0 {
				return nil, externalOutcome(code)
			}
			switch state {
			case C.AID_EXT_SOCKET_LISTENER:
				if rows >= maxRows {
					full = true
					continue
				}
				rows++
				listener, ok := row.raw()
				if !ok {
					result = Failed
					continue
				}
				out = append(out, listener)
			case C.AID_EXT_SOCKET_FAILED:
				failed = true
			}
		}
		if failed {
			result = Failed
		} else if full && result == Found {
			result = Limited
		}
		return out, result
	}
}

func (d *darwinExternal) cwd(pid int) ([]byte, int64, uint64, Outcome) {
	var length C.int
	var device C.uint32_t
	var inode C.uint64_t
	code := C.aid_ext_cwd(C.int(pid), (*C.char)(unsafe.Pointer(&d.path[0])), C.int(len(d.path)), &length, &device, &inode)
	if code != 0 {
		return nil, 0, 0, externalOutcome(code)
	}
	// syscall.Stat_t.Dev is the same 32 bits, signed.
	return append([]byte(nil), d.path[:int(length)]...), int64(int32(uint32(device))), uint64(inode), Found
}

func (d *darwinExternal) signal(pid int, version int32, sig ExternalSignal) Outcome {
	kill := C.int(0)
	switch sig {
	case ExternalTerminate:
	case ExternalKill:
		kill = 1
	default:
		return Failed
	}
	return externalOutcome(C.aid_ext_signal(d.signalFn, C.int(pid), C.int32_t(version), kill))
}

// session uses the native per-process query, never a signalling helper.
func (d *darwinExternal) session(pid int) (int, Outcome) {
	sid, err := SessionOf(pid)
	if err != nil || sid <= 0 {
		return 0, Failed
	}
	return sid, Found
}
