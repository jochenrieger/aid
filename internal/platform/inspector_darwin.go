//go:build darwin && cgo

package platform

/*
#include <errno.h>
#include <libproc.h>
#include <netinet/in.h>
#include <stddef.h>
#include <stdint.h>
#include <stdlib.h>
#include <string.h>
#include <sys/proc_info.h>
#include <sys/proc.h>
#include <sys/socket.h>
#include <sys/sysctl.h>
#include <sys/un.h>

// Fixed-width rows mirrored by Go structs in darwin_decode.go.
typedef struct {
	int32_t pid;
	int32_t ppid;
	uint32_t uid;
	int32_t usec;
	int64_t sec;
	char command[MAXCOMLEN + 1];
	uint8_t state;
} aid_process;

typedef struct {
	int32_t family;
	int32_t port;
	uint8_t mapped;
	uint8_t address[16];
} aid_listener;

typedef struct {
	uint32_t uid;
	int32_t usec;
	int64_t sec;
	char name[2 * MAXCOMLEN + 1];
	int32_t ppid;
} aid_identity;

enum {
	AID_PROCESS_STATE_OFFSET = offsetof(aid_process, state),
	AID_ABI = -1,           // a structure size differs from this build
	AID_FDS_FULL = 1,       // the descriptor buffer may be too small
	AID_ROWS_FULL = 2,      // more listeners than output rows
	AID_SOCKET_FAILED = 4,  // unexpected socket read failure
};

// Every function returns 0, an errno value or AID_ABI. No memory is retained
// and nothing is allocated; all buffers belong to the caller.

static int aid_processes(void *table, size_t table_len, aid_process *out, int cap, int *count) {
	int mib[3] = {CTL_KERN, KERN_PROC, KERN_PROC_ALL};
	size_t len = table_len;
	if (sysctl(mib, 3, table, &len, NULL, 0) != 0) return errno;
	if (len % sizeof(struct kinfo_proc) != 0) return AID_ABI;
	size_t rows = len / sizeof(struct kinfo_proc);
	if (rows > (size_t)cap) return ENOMEM;
	for (size_t i = 0; i < rows; i++) {
		struct kinfo_proc row;
		memcpy(&row, (const char *)table + i * sizeof row, sizeof row);
		aid_process *p = &out[i];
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

static int aid_arguments(int pid, void *out, size_t cap, size_t *len) {
	int mib[3] = {CTL_KERN, KERN_PROCARGS2, pid};
	size_t n = cap;
	if (sysctl(mib, 3, out, &n, NULL, 0) != 0) return errno;
	*len = n;
	return 0;
}

static int aid_listeners(int pid, void *fds, int fds_len, aid_listener *out, int cap, int *count, int *flags) {
	*count = 0;
	*flags = 0;
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, fds_len);
	if (n <= 0) return errno;
	if (n % (int)sizeof(struct proc_fdinfo) != 0) return AID_ABI;
	if (n >= fds_len) {
		*flags |= AID_FDS_FULL;
		return 0;
	}
	for (int i = 0; i < n / (int)sizeof(struct proc_fdinfo); i++) {
		struct proc_fdinfo fd;
		memcpy(&fd, (const char *)fds + (size_t)i * sizeof fd, sizeof fd);
		if (fd.proc_fdtype != PROX_FDTYPE_SOCKET) continue;
		struct socket_fdinfo info;
		errno = 0;
		int r = proc_pidfdinfo(pid, fd.proc_fd, PROC_PIDFDSOCKETINFO, &info, sizeof info);
		if (r != (int)sizeof info) {
			if (r > 0) return AID_ABI;
			// Closed, or closed and reused for another kind of file, since the
			// list was read: it is not a listening socket now.
			if (errno == EBADF || errno == ENOTSOCK) continue;
			if (errno == ESRCH) return ESRCH;
			*flags |= AID_SOCKET_FAILED;
			continue;
		}
		if (info.psi.soi_kind != SOCKINFO_TCP) continue;
		const struct tcp_sockinfo *tcp = &info.psi.soi_proto.pri_tcp;
		if (tcp->tcpsi_state != TSI_S_LISTEN) continue;
		if (info.psi.soi_family != AF_INET && info.psi.soi_family != AF_INET6) {
			*flags |= AID_SOCKET_FAILED;
			continue;
		}
		if (*count >= cap) {
			*flags |= AID_ROWS_FULL;
			continue;
		}
		aid_listener *l = &out[*count];
		memset(l, 0, sizeof *l);
		l->port = ntohs((uint16_t)tcp->tcpsi_ini.insi_lport);
		if (info.psi.soi_family == AF_INET) {
			l->family = 4;
			memcpy(l->address + 12, &tcp->tcpsi_ini.insi_laddr.ina_46.i46a_addr4, 4);
		} else {
			l->family = 6;
			memcpy(l->address, &tcp->tcpsi_ini.insi_laddr.ina_6, 16);
			uint8_t v = tcp->tcpsi_ini.insi_vflag;
			l->mapped = (v & INI_IPV4) != 0 && (v & INI_IPV6) == 0;
		}
		(*count)++;
	}
	return 0;
}

static int aid_identity_read(int pid, aid_identity *out) {
	struct proc_bsdinfo info;
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDTBSDINFO, 0, &info, sizeof info);
	if (n != (int)sizeof info) return n > 0 ? AID_ABI : (errno ? errno : ESRCH);
	memset(out, 0, sizeof *out);
	out->uid = info.pbi_uid;
	out->ppid = (int32_t)info.pbi_ppid;
	out->sec = (int64_t)info.pbi_start_tvsec;
	out->usec = (int32_t)info.pbi_start_tvusec;
	// lsof reports the registered name and falls back to the command name.
	if (info.pbi_name[0]) {
		memcpy(out->name, info.pbi_name, strnlen(info.pbi_name, sizeof info.pbi_name));
	} else {
		memcpy(out->name, info.pbi_comm, strnlen(info.pbi_comm, sizeof info.pbi_comm));
	}
	return 0;
}

static int aid_cwd(int pid, char *out, int cap, int *len) {
	struct proc_vnodepathinfo info;
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDVNODEPATHINFO, 0, &info, sizeof info);
	if (n != (int)sizeof info) return n > 0 ? AID_ABI : (errno ? errno : ESRCH);
	size_t l = strnlen(info.pvi_cdir.vip_path, sizeof info.pvi_cdir.vip_path);
	if (l > (size_t)cap) return AID_ABI;
	memcpy(out, info.pvi_cdir.vip_path, l);
	*len = (int)l;
	return 0;
}

// aid_named lists the processes of one user whose kernel name equals name.
static int aid_named(uint32_t uid, const char *name, int *pids, int cap, int *out, int out_cap, int *count, int *full) {
	*count = 0;
	*full = 0;
	errno = 0;
	int n = proc_listpids(PROC_UID_ONLY, uid, pids, cap * (int)sizeof(int));
	if (n <= 0) return errno ? errno : ESRCH;
	if (n % (int)sizeof(int) != 0) return AID_ABI;
	if (n >= cap * (int)sizeof(int)) *full = 1;
	for (int i = 0; i < n / (int)sizeof(int); i++) {
		char found[2 * MAXCOMLEN + 1];
		memset(found, 0, sizeof found);
		if (pids[i] <= 0) continue;
		errno = 0;
		if (proc_name(pids[i], found, sizeof found) <= 0) {
			// A process that exited since the list was read has no name. Any
			// other failure leaves the list incomplete.
			if (errno != 0 && errno != ESRCH) *full = 1;
			continue;
		}
		if (strncmp(found, name, sizeof found) != 0) continue;
		if (*count >= out_cap) {
			*full = 1;
			break;
		}
		out[(*count)++] = pids[i];
	}
	return 0;
}

// aid_open_path copies the first path that contains marker among the files
// and directories the process holds open. matches is 0 for none, 1 when every
// such descriptor has that same path, and more when another path also matches.
// full is set when the list may be incomplete: the descriptor buffer was too
// small or a descriptor could not be read for an unexpected reason.
static int aid_open_path(int pid, const char *marker, void *fds, int fds_len, char *out, int cap, int *len, int *matches, int *full) {
	*len = 0;
	*matches = 0;
	*full = 0;
	errno = 0;
	int n = proc_pidinfo(pid, PROC_PIDLISTFDS, 0, fds, fds_len);
	if (n <= 0) return errno ? errno : ESRCH;
	if (n % (int)sizeof(struct proc_fdinfo) != 0) return AID_ABI;
	if (n >= fds_len) {
		*full = 1;
		return 0;
	}
	for (int i = 0; i < n / (int)sizeof(struct proc_fdinfo); i++) {
		struct proc_fdinfo fd;
		memcpy(&fd, (const char *)fds + (size_t)i * sizeof fd, sizeof fd);
		if (fd.proc_fdtype != PROX_FDTYPE_VNODE) continue;
		struct vnode_fdinfowithpath info;
		errno = 0;
		int r = proc_pidfdinfo(pid, fd.proc_fd, PROC_PIDFDVNODEPATHINFO, &info, sizeof info);
		if (r != (int)sizeof info) {
			if (r > 0) return AID_ABI;
			if (errno == ESRCH) return ESRCH;
			// Closed, or closed and reused for another kind of descriptor,
			// since the list was read. Any other error leaves the answer
			// incomplete.
			if (errno != EBADF && errno != ENOTSUP && errno != ENOENT) *full = 1;
			continue;
		}
		size_t l = strnlen(info.pvip.vip_path, sizeof info.pvip.vip_path);
		if (l == sizeof info.pvip.vip_path || strstr(info.pvip.vip_path, marker) == NULL) continue;
		if (*matches > 0 && ((size_t)*len != l || memcmp(out, info.pvip.vip_path, l) != 0)) {
			(*matches)++;
			continue;
		}
		if (l > (size_t)cap) return AID_ABI;
		memcpy(out, info.pvip.vip_path, l);
		*len = (int)l;
		if (*matches == 0) *matches = 1;
	}
	return 0;
}

static int aid_path(int pid, char *out, int cap, int *len) {
	errno = 0;
	int n = proc_pidpath(pid, out, (uint32_t)cap);
	if (n <= 0) return errno ? errno : ESRCH;
	if (n >= cap) return AID_ABI;
	*len = n;
	return 0;
}
*/
import "C"

import (
	"net"
	"syscall"
	"unsafe"
)

const (
	initialTable = 2 << 20  // process table bytes, about 3,200 rows
	maxTable     = 32 << 20 // about 50,000 rows
	initialFDs   = 8 << 10  // descriptor list bytes, 1,024 descriptors
	maxFDs       = 1 << 20  // 131,072 descriptors per process
	maxArguments = 4 << 20
	maxRows      = 1024 // listeners returned per process and call
)

// darwin reads the process table and argument areas through sysctl and
// descriptors, working directories, executable paths and the identity recheck
// through libproc.
// It holds no C memory. Each call inspects at most one process; the longest
// one reads maxFDs descriptors, each with one short kernel call.
type darwin struct {
	table         []byte
	processes     []kernelProcess
	lowTablePolls int
	arguments     []byte
	fds           []byte
	fdLimit       int
	rows          []kernelListener
	path          [1024]byte
}

func bridgeLayoutCompatible() bool {
	return unsafe.Sizeof(kernelProcess{}) == uintptr(C.sizeof_aid_process) &&
		unsafe.Offsetof(kernelProcess{}.State) == uintptr(C.AID_PROCESS_STATE_OFFSET) &&
		int(darwinStateZombie) == int(C.SZOMB) &&
		unsafe.Sizeof(kernelListener{}) == uintptr(C.sizeof_aid_listener) &&
		unsafe.Sizeof(kernelIdentity{}) == uintptr(C.sizeof_aid_identity)
}

func newInspector() (Inspector, string) {
	if !bridgeLayoutCompatible() {
		return nil, "native-bridge-layout-mismatch"
	}
	// The kernel rejects a buffer above kern.argmax, and a buffer smaller than
	// the argument area receives its tail, which does not contain argv[0].
	limit, err := syscall.SysctlUint32("kern.argmax")
	if err != nil || limit == 0 || limit > maxArguments {
		return nil, "native-argument-limit-unavailable"
	}
	return &darwin{table: make([]byte, initialTable), arguments: make([]byte, int(limit)), fds: make([]byte, initialFDs), fdLimit: maxFDs, rows: make([]kernelListener, maxRows)}, ""
}

func (d *darwin) Backend() string { return "darwin-sysctl-libproc" }

func outcome(code C.int) Outcome { return outcomeOf(int(code)) }

// outcomeOf maps a bridge result: zero, AID_ABI or an errno value.
func outcomeOf(code int) Outcome {
	switch {
	case code == 0:
		return Found
	case code == C.AID_ABI:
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

func (d *darwin) Processes() ([]RawProcess, Outcome) {
	for {
		capacity := len(d.table) / int(C.sizeof_struct_kinfo_proc)
		if cap(d.processes) < capacity {
			d.processes = make([]kernelProcess, capacity)
		}
		d.processes = d.processes[:capacity]
		var count C.int
		code := C.aid_processes(unsafe.Pointer(&d.table[0]), C.size_t(len(d.table)), (*C.aid_process)(unsafe.Pointer(&d.processes[0])), C.int(capacity), &count)
		if syscall.Errno(code) == syscall.ENOMEM {
			if len(d.table) >= maxTable {
				return nil, Limited
			}
			d.table = make([]byte, 2*len(d.table))
			continue
		}
		if code != 0 {
			return nil, outcome(code)
		}
		out := make([]RawProcess, 0, int(count))
		for _, row := range d.processes[:int(count)] {
			out = append(out, row.raw())
		}
		// Reclaim oversized high-water buffers after sustained low usage without oscillating.
		usedBytes := int(count) * int(C.sizeof_struct_kinfo_proc)
		if len(d.table) > initialTable && usedBytes*4 < len(d.table) {
			d.lowTablePolls++
			if d.lowTablePolls >= 12 {
				nextLen := max(initialTable, len(d.table)/2)
				d.table = make([]byte, nextLen)
				d.processes = make([]kernelProcess, nextLen/int(C.sizeof_struct_kinfo_proc))
				d.lowTablePolls = 0
			}
		} else {
			d.lowTablePolls = 0
		}
		return out, Found
	}
}

func (d *darwin) Label(pid int) ([]byte, Outcome) {
	var length C.size_t
	code := C.aid_arguments(C.int(pid), unsafe.Pointer(&d.arguments[0]), C.size_t(len(d.arguments)), &length)
	// The kernel answers EINVAL for an exited, zombie or restricted process.
	if syscall.Errno(code) == syscall.EINVAL {
		return nil, Gone
	}
	if code != 0 {
		return nil, outcome(code)
	}
	if int(length) >= len(d.arguments) {
		return nil, Limited
	}
	label, ok := argv0(d.arguments[:int(length)])
	if !ok {
		return nil, Gone
	}
	return label, Found
}

func (d *darwin) Listeners(pid int) ([]RawListener, Outcome) {
	for {
		var count, flags C.int
		code := C.aid_listeners(C.int(pid), unsafe.Pointer(&d.fds[0]), C.int(len(d.fds)), (*C.aid_listener)(unsafe.Pointer(&d.rows[0])), C.int(len(d.rows)), &count, &flags)
		if code != 0 {
			return nil, outcome(code)
		}
		if flags&C.AID_FDS_FULL != 0 {
			if len(d.fds) >= d.fdLimit {
				return nil, Limited
			}
			d.fds = make([]byte, 2*len(d.fds))
			continue
		}
		result := Found
		var out []RawListener
		for _, row := range d.rows[:int(count)] {
			listener, ok := row.raw()
			if !ok {
				result = Failed
				continue
			}
			out = append(out, listener)
		}
		if flags&C.AID_SOCKET_FAILED != 0 {
			result = Failed
		} else if flags&C.AID_ROWS_FULL != 0 && result == Found {
			result = Limited
		}
		return out, result
	}
}

func (d *darwin) Identity(pid int) (RawIdentity, Outcome) { return identityOf(pid) }

func identityOf(pid int) (RawIdentity, Outcome) {
	var row kernelIdentity
	code := C.aid_identity_read(C.int(pid), (*C.aid_identity)(unsafe.Pointer(&row)))
	if code != 0 {
		return RawIdentity{}, outcome(code)
	}
	return row.raw(), Found
}

func (d *darwin) CWD(pid int) ([]byte, Outcome) {
	var length C.int
	code := C.aid_cwd(C.int(pid), (*C.char)(unsafe.Pointer(&d.path[0])), C.int(len(d.path)), &length)
	if code != 0 {
		return nil, outcome(code)
	}
	if length == 0 {
		return nil, Gone
	}
	return append([]byte(nil), d.path[:int(length)]...), Found
}

func (d *darwin) Executable(pid int) ([]byte, Outcome) { return executableOf(pid) }

// executableOf asks the kernel for the path of the running program. It opens
// no file. A path that does not fit the buffer is Incompatible.
func executableOf(pid int) ([]byte, Outcome) {
	var buffer [C.PROC_PIDPATHINFO_MAXSIZE]byte
	var length C.int
	code := C.aid_path(C.int(pid), (*C.char)(unsafe.Pointer(&buffer[0])), C.int(len(buffer)), &length)
	if code != 0 {
		return nil, outcome(code)
	}
	return append([]byte(nil), buffer[:int(length)]...), Found
}

// peers identifies the process that listens behind a connected Unix socket. It
// shares no buffer with darwin and may run while a scan is in progress.
type peers struct{}

func newPeerInspector() (PeerInspector, string) { return peers{}, "" }

func (peers) PeerPID(conn *net.UnixConn) (int, Outcome) {
	raw, err := conn.SyscallConn()
	if err != nil {
		return 0, Failed
	}
	pid, outcome := 0, Failed
	if raw.Control(func(fd uintptr) {
		value, err := syscall.GetsockoptInt(int(fd), C.SOL_LOCAL, C.LOCAL_PEERPID)
		if err == nil && value > 0 {
			pid, outcome = value, Found
		}
	}) != nil {
		return 0, Failed
	}
	return pid, outcome
}

func (peers) Identity(pid int) (RawIdentity, Outcome) { return identityOf(pid) }

// Named, OpenPath and ListensOn allocate their own buffers on every call.
const (
	maxNamedProcesses = 16384 // processes of one user examined by name
	maxNamedMatches   = 16
	serviceFDs        = 64 << 10 // descriptor list bytes, 8,192 descriptors
)

func newServiceInspector() (ServiceInspector, string) {
	// ListensOn has C fill kernelListener rows in Go memory.
	if unsafe.Sizeof(kernelListener{}) != uintptr(C.sizeof_aid_listener) || unsafe.Sizeof(kernelIdentity{}) != uintptr(C.sizeof_aid_identity) {
		return nil, "native-bridge-layout-mismatch"
	}
	return peers{}, ""
}

func (peers) Named(name string, uid int) ([]int, Outcome) {
	if name == "" || len(name) > 2*C.MAXCOMLEN || uid < 0 {
		return nil, Failed
	}
	text := C.CString(name)
	defer C.free(unsafe.Pointer(text))
	all := make([]C.int, maxNamedProcesses)
	found := make([]C.int, maxNamedMatches)
	var count, full C.int
	code := C.aid_named(C.uint32_t(uid), text, &all[0], C.int(len(all)), &found[0], C.int(len(found)), &count, &full)
	if code != 0 {
		return nil, outcome(code)
	}
	out := []int{}
	for _, pid := range found[:int(count)] {
		out = append(out, int(pid))
	}
	if full != 0 {
		return out, Limited
	}
	return out, Found
}

func (peers) OpenPath(pid int, marker string) ([]byte, Outcome) {
	if marker == "" {
		return nil, Failed
	}
	text := C.CString(marker)
	defer C.free(unsafe.Pointer(text))
	fds := make([]byte, serviceFDs)
	var buffer [C.MAXPATHLEN]byte
	var length, matches, full C.int
	code := C.aid_open_path(C.int(pid), text, unsafe.Pointer(&fds[0]), C.int(len(fds)), (*C.char)(unsafe.Pointer(&buffer[0])), C.int(len(buffer)), &length, &matches, &full)
	switch {
	case code != 0:
		return nil, outcome(code)
	case full != 0 || matches > 1:
		// Too many descriptors to examine, or more than one such file: no
		// single answer.
		return nil, Limited
	case matches == 0:
		return nil, Gone
	}
	return append([]byte(nil), buffer[:int(length)]...), Found
}

func (peers) ListensOn(pid int, family, address string, port int) (bool, Outcome) {
	fds := make([]byte, serviceFDs)
	rows := make([]kernelListener, maxRows)
	var count, flags C.int
	code := C.aid_listeners(C.int(pid), unsafe.Pointer(&fds[0]), C.int(len(fds)), (*C.aid_listener)(unsafe.Pointer(&rows[0])), C.int(len(rows)), &count, &flags)
	if code != 0 {
		return false, outcome(code)
	}
	for _, row := range rows[:int(count)] {
		if listener, ok := row.raw(); ok && listener.Family == family && listener.Address == address && listener.Port == port {
			return true, Found
		}
	}
	if flags != 0 {
		// The list may be incomplete, so "not found" is not established.
		return false, Limited
	}
	return false, Found
}

func (peers) Executable(pid int) ([]byte, Outcome) { return executableOf(pid) }
