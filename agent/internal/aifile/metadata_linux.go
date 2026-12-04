package aifile

import "golang.org/x/sys/unix"

// POSIX ACLs, SELinux labels and file capabilities are exposed as xattrs on
// Linux. This phase refuses them instead of silently dropping or copying them.
func supportedEditMetadata(fd int) error {
	size, err := unix.Flistxattr(fd, nil)
	if err != nil {
		return failure("file_metadata_unverified")
	}
	if size != 0 {
		return failure("file_metadata_unsupported")
	}
	return nil
}

func supportedStagedMetadata(fd int) error { return supportedEditMetadata(fd) }
