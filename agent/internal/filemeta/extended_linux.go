// Package filemeta checks for metadata that an atomic file replacement would lose.
package filemeta

import "golang.org/x/sys/unix"

// HasExtended checks the open inode, including ACLs, security labels and capabilities.
func HasExtended(fd int) (bool, error) {
	return hasExtended(fd, unix.Flistxattr, unix.Fgetxattr)
}

func hasExtended(fd int, list func(int, []byte) (int, error), get func(int, string, []byte) (int, error)) (bool, error) {
	size, err := list(fd, nil)
	if err != nil || size == 0 {
		return false, err
	}
	// DSM can include internal attributes in the size but omit them from the
	// returned names. Bound the allocation to Linux's 64 KiB list limit.
	n, err := list(fd, make([]byte, min(size, 64<<10)))
	if err != nil || n != 0 {
		return n > 0, err
	}
	// DSM also omits inherited ACLs from the list. Probe the effective ACL
	// before accepting an empty result. Linux-mode files return EOPNOTSUPP.
	_, err = get(fd, "system.syno_acl_inherit", nil)
	switch err {
	case nil:
		return true, nil
	case unix.EOPNOTSUPP, unix.ENODATA:
		return false, nil
	default:
		return false, err
	}
}
