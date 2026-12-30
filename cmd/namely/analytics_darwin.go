//go:build darwin && cgo

package main

/*
#include <errno.h>
#include <stdlib.h>
#include <sys/types.h>
#include <sys/acl.h>

static int analytics_acl(const char *path, int *allow) {
	acl_t acl = acl_get_link_np(path, ACL_TYPE_EXTENDED);
	if (!acl) {
		// Darwin reports no extended ACL as ENOENT.
		return errno == ENOENT ? 0 : errno;
	}
	acl_entry_t entry;
	int next = ACL_FIRST_ENTRY;
	int result = 0;
	for (;;) {
		if (acl_get_entry(acl, next, &entry) != 0) {
			result = errno == EINVAL ? 0 : errno;
			break;
		}
		acl_tag_t tag;
		if (acl_get_tag_type(entry, &tag) != 0) {
			result = errno;
			break;
		}
		if (tag == ACL_EXTENDED_ALLOW) {
			*allow = 1;
			break;
		}
		next = ACL_NEXT_ENTRY;
	}
	acl_free(acl);
	return result;
}
*/
import "C"

import (
	"fmt"
	"syscall"
	"unsafe"
)

func checkAnalyticsACL(path string) error {
	name := C.CString(path)
	defer C.free(unsafe.Pointer(name))
	var allow C.int
	if errno := C.analytics_acl(name, &allow); errno != 0 {
		return fmt.Errorf("check analytics ACL on %s: %w", path, syscall.Errno(errno))
	}
	if allow != 0 {
		return fmt.Errorf("unsafe access-granting ACL on %s", path)
	}
	return nil
}
