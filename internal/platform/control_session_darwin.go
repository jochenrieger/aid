//go:build darwin && cgo

package platform

/*
#include <libproc.h>
#include <stdint.h>
#include <string.h>
#include <sys/proc.h>
#include <sys/sysctl.h>
#include <unistd.h>

// aid_process_row reads the one process table row of pid. It returns 1 only
// for a complete row that names this pid.
static int aid_process_row(int pid, uint32_t *uid, int64_t *sec, int32_t *usec, uint8_t *state) {
	int mib[4] = {CTL_KERN, KERN_PROC, KERN_PROC_PID, pid};
	struct kinfo_proc row;
	size_t len = sizeof(row);
	memset(&row, 0, sizeof(row));
	if (sysctl(mib, 4, &row, &len, NULL, 0) != 0) return 0;
	if (len != sizeof(row) || row.kp_proc.p_pid != pid) return 0;
	*uid = row.kp_eproc.e_ucred.cr_uid;
	*sec = (int64_t)row.kp_proc.p_starttime.tv_sec;
	*usec = (int32_t)row.kp_proc.p_starttime.tv_usec;
	*state = (uint8_t)row.kp_proc.p_stat;
	return 1;
}
*/
import "C"

import (
	"time"
	"unsafe"
)

// SessionOf returns the session ID of one process; zero names the caller.
// The error is the kernel's: ESRCH for a process that does not exist.
func SessionOf(pid int) (int, error) {
	sid, err := C.getsid(C.pid_t(pid))
	if sid < 0 {
		return 0, err
	}
	return int(sid), nil
}

// maxAllPIDs bounds the one process ID list read for a session walk.
const maxAllPIDs = 32768

// AllPIDs lists the process IDs the kernel reports at one instant. It is the
// bounded base of the local server controls' session walk: the caller asks
// the kernel for the session of each ID and keeps only the members of a
// session it created itself. Nothing else about a process is read here.
// Limited means the list filled the bound and may be incomplete.
func AllPIDs() ([]int, Outcome) {
	buffer := make([]C.int, maxAllPIDs)
	n := int(C.proc_listallpids(unsafe.Pointer(&buffer[0]), C.int(len(buffer))*C.int(unsafe.Sizeof(buffer[0]))))
	if n <= 0 {
		return nil, Failed
	}
	if n > len(buffer) {
		n = len(buffer)
	}
	out := make([]int, 0, n)
	for _, pid := range buffer[:n] {
		if pid > 0 {
			out = append(out, int(pid))
		}
	}
	if n >= len(buffer) {
		return out, Limited
	}
	return out, Found
}

// ZombieOf reports the user and start identity of one process only when the
// kernel's own table row positively shows it as a zombie: an ended process
// that waits to be reaped and can start nothing any more. It is one bounded
// read of that row. Everything else is unproven: no such process, a process
// in any other state, an incomplete row or one without a start identity.
// A zombie has no session to ask for, which is why the session walk needs
// this proof to tell it from a process that vanished.
func ZombieOf(pid int) (uid int64, start time.Time, proven bool) {
	if pid <= 0 || int(darwinStateZombie) != int(C.SZOMB) {
		return 0, time.Time{}, false
	}
	var (
		rowUID uint32
		sec    int64
		usec   int32
		state  uint8
	)
	if C.aid_process_row(C.int(pid), (*C.uint32_t)(&rowUID), (*C.int64_t)(&sec), (*C.int32_t)(&usec), (*C.uint8_t)(&state)) != 1 {
		return 0, time.Time{}, false
	}
	start = startTime(sec, usec)
	if state != darwinStateZombie || start.IsZero() {
		return 0, time.Time{}, false
	}
	return int64(rowUID), start, true
}
