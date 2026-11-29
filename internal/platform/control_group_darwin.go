//go:build darwin && cgo

package platform

/*
#include <libproc.h>
#include <sys/proc_info.h>
*/
import "C"

import "unsafe"

// maxGroupMembers bounds the members read of one process group.
const maxGroupMembers = 256

// GroupMembers lists the processes of one process group. It is a targeted
// read for the local server controls: the caller names a group it created
// itself, and no other process is examined. Limited means the group has more
// members than the bound, so the list is incomplete.
func GroupMembers(pgid int) ([]int, Outcome) {
	if pgid <= 1 {
		return nil, Failed
	}
	buffer := make([]C.int, maxGroupMembers+1)
	n := C.proc_listpids(C.PROC_PGRP_ONLY, C.uint32_t(pgid), unsafe.Pointer(&buffer[0]), C.int(len(buffer))*C.int(unsafe.Sizeof(buffer[0])))
	if n < 0 {
		return nil, Failed
	}
	out := []int{}
	for _, pid := range buffer[:int(n)/int(unsafe.Sizeof(buffer[0]))] {
		if pid > 0 {
			out = append(out, int(pid))
		}
	}
	if len(out) > maxGroupMembers {
		return out[:maxGroupMembers], Limited
	}
	return out, Found
}
