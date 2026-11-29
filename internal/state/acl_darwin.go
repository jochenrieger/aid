//go:build darwin && cgo

package state

/*
#include <errno.h>
#include <sys/acl.h>
// Permit absent/empty ACLs and DENY-only entries (such as macOS Finder's
// "everyone deny delete"), but fail closed on any ALLOW entry or error so
// another principal cannot keep write/replace access past chmod 0700.
static int aid_private_acl(int fd) {
	acl_t acl = acl_get_fd_np(fd, ACL_TYPE_EXTENDED);
	if (!acl) return errno == ENOENT;
	acl_entry_t entry;
	int entry_id = ACL_FIRST_ENTRY;
	int safe = 1;
	for (;;) {
		errno = 0;
		int r = acl_get_entry(acl, entry_id, &entry);
		if (r == -1) {
			if (errno != EINVAL) safe = 0;
			break;
		}
		acl_tag_t tag;
		if (acl_get_tag_type(entry, &tag) != 0 || tag != ACL_EXTENDED_DENY) {
			safe = 0;
			break;
		}
		entry_id = ACL_NEXT_ENTRY;
	}
	acl_free(acl);
	return safe;
}
*/
import "C"

import (
	"os"
	"runtime"
)

// NoACLGrants checks a held descriptor before accepting private state or a release file.
func NoACLGrants(file *os.File) bool {
	if file == nil {
		return false
	}
	ok := C.aid_private_acl(C.int(file.Fd())) == 1
	runtime.KeepAlive(file)
	return ok
}
