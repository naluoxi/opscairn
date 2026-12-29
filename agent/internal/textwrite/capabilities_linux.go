package textwrite

import (
	"os"

	"golang.org/x/sys/unix"
)

func checkCapabilities(file *os.File) error {
	// The kernel can remove file capabilities on an ordinary data write.
	_, err := unix.Fgetxattr(int(file.Fd()), "security.capability", nil)
	if err == unix.ENODATA || err == unix.EOPNOTSUPP {
		return nil
	}
	return ErrMetadata
}
