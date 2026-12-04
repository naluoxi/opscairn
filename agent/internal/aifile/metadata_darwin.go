package aifile

import (
	"encoding/binary"
	"runtime"
	"unsafe"

	"golang.org/x/sys/unix"
)

func supportedEditMetadata(fd int) error {
	size, err := unix.Flistxattr(fd, nil)
	if err != nil {
		return failure("file_metadata_unverified")
	}
	if size != 0 {
		return failure("file_metadata_unsupported")
	}
	return supportedDarwinACL(fd)
}

func supportedDarwinACL(fd int) error {
	var stat unix.Stat_t
	if unix.Fstat(fd, &stat) != nil {
		return failure("file_metadata_unverified")
	}
	if stat.Flags != 0 {
		return failure("file_metadata_unsupported")
	}
	// Darwin ACLs are extended-security attributes, not listxattr entries.
	// The result begins with a uint32 size and an attrreference_t (offset,length).
	attributes := unix.Attrlist{Bitmapcount: 5, Commonattr: unix.ATTR_CMN_EXTENDED_SECURITY}
	var result [16 * 1024]byte
	_, _, errno := unix.Syscall6(unix.SYS_FGETATTRLIST, uintptr(fd), uintptr(unsafe.Pointer(&attributes)),
		uintptr(unsafe.Pointer(&result[0])), uintptr(len(result)), 0, 0)
	runtime.KeepAlive(&attributes)
	runtime.KeepAlive(&result)
	if errno != 0 || binary.NativeEndian.Uint32(result[:4]) < 12 {
		return failure("file_metadata_unverified")
	}
	if binary.NativeEndian.Uint32(result[8:12]) != 0 {
		return failure("file_metadata_unsupported")
	}
	return nil
}

// Newly created Darwin files may receive OS provenance automatically. No prior
// xattrs are copied; inherited ACLs or flags must still stop publication.
func supportedStagedMetadata(fd int) error { return supportedDarwinACL(fd) }
