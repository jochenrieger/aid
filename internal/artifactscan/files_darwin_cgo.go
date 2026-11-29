//go:build darwin && cgo

package artifactscan

/*
#include <errno.h>
#include <stdlib.h>
#include <string.h>
#include <sys/attr.h>
#include <unistd.h>

struct aid_name_attr_buf {
	u_int32_t length;
	attrreference_t name_ref;
	char name_buf[1024];
};

static int aid_getattrlistat_name(int dirfd, const char *name, char *out, size_t out_cap, size_t *out_len) {
	struct attrlist al;
	memset(&al, 0, sizeof(al));
	al.bitmapcount = ATTR_BIT_MAP_COUNT;
	al.commonattr = ATTR_CMN_NAME;

	struct aid_name_attr_buf buf;
	memset(&buf, 0, sizeof(buf));
	if (getattrlistat(dirfd, name, &al, &buf, sizeof(buf), FSOPT_NOFOLLOW) != 0) {
		return errno ? errno : EIO;
	}
	if (buf.name_ref.attr_length == 0) {
		return EIO;
	}
	size_t ref_off = (size_t)((const char *)&buf.name_ref - (const char *)&buf);
	if (buf.name_ref.attr_dataoffset < 0) {
		return EIO;
	}
	size_t offset = ref_off + (size_t)buf.name_ref.attr_dataoffset;
	if (offset >= sizeof(buf)) {
		return EIO;
	}
	size_t avail = sizeof(buf) - offset;
	size_t attr_len = (size_t)buf.name_ref.attr_length;
	if (attr_len > avail) {
		return EIO;
	}
	const char *src = (const char *)&buf + offset;
	size_t n = strnlen(src, attr_len);
	if (n == 0 || n >= out_cap) {
		return ENAMETOOLONG;
	}
	memcpy(out, src, n);
	out[n] = '\0';
	*out_len = n;
	return 0;
}
*/
import "C"

import (
	"fmt"
	"os"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

func canonicalChildNamePlatform(parentDir *os.File, name string) (string, bool, error) {
	if parentDir == nil || name == "" || strings.ContainsRune(name, 0) {
		return "", true, fmt.Errorf("invalid canonical name lookup input")
	}
	cname := C.CString(name)
	defer C.free(unsafe.Pointer(cname))
	var outBuf [1024]C.char
	var outLen C.size_t
	rc := C.aid_getattrlistat_name(C.int(parentDir.Fd()), cname, &outBuf[0], C.size_t(len(outBuf)), &outLen)
	runtime.KeepAlive(parentDir)
	if rc != 0 {
		err := syscall.Errno(rc)
		if err == syscall.ENOTSUP || err == syscall.ENOSYS {
			return "", false, nil
		}
		return "", true, err
	}
	return C.GoStringN(&outBuf[0], C.int(outLen)), true, nil
}
