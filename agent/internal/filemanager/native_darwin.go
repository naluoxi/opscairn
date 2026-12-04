package filemanager

import (
	"bytes"
	"context"
	"errors"
	"path/filepath"
	"runtime"
	"sync"

	"github.com/ebitengine/purego"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func Supported() bool { return false }

func (m *Manager) Handle(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if request.Operation != "read_text" && request.Operation != "save_text" {
		return filemanagement.Response{}, errUnsupported
	}
	dir, err := openDirectory(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer dir.file.Close()
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	if request.Operation == "read_text" {
		return dir.readText()
	}
	release, err := m.lock(ctx, filepath.Join(dir.path, dir.name))
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer release()
	return dir.saveText(ctx, request)
}

type darwinMetadataFunctions struct {
	getACL   func(int32, uint32) uintptr
	freeACL  func(uintptr) int32
	errno    func() *int32
	copyFile func(int32, int32, uintptr, uint32) int32
}

var darwinMetadata = sync.OnceValues(func() (darwinMetadataFunctions, error) {
	var calls darwinMetadataFunctions
	lib, err := purego.Dlopen("/usr/lib/libSystem.B.dylib", purego.RTLD_LOCAL|purego.RTLD_NOW)
	if err != nil {
		return calls, err
	}
	purego.RegisterLibFunc(&calls.getACL, lib, "acl_get_fd_np")
	purego.RegisterLibFunc(&calls.freeACL, lib, "acl_free")
	purego.RegisterLibFunc(&calls.errno, lib, "__error")
	purego.RegisterLibFunc(&calls.copyFile, lib, "fcopyfile")
	return calls, nil
})

func plainMetadata(fd int) error {
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return err
	}
	if stat.Flags != 0 {
		return errMetadata
	}
	count, err := unix.Flistxattr(fd, nil)
	if err != nil {
		return errMetadata
	}
	if count != 0 {
		// The OS commonly stamps provenance on newly created files.
		// All other extended attributes remain outside the text contract.
		var attributes [len(darwinProvenance) + 1]byte
		listed, err := unix.Flistxattr(fd, attributes[:])
		if err != nil || listed != len(attributes) || string(attributes[:]) != darwinProvenance+"\x00" {
			return errMetadata
		}
	}
	calls, err := darwinMetadata()
	if err != nil {
		return errMetadata
	}
	// errno belongs to the native thread for the duration of the ACL query.
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const aclTypeExtended = 0x100
	errno := calls.errno()
	*errno = 0
	acl := calls.getACL(int32(fd), aclTypeExtended)
	if acl != 0 {
		calls.freeACL(acl)
		return errMetadata
	}
	if *errno != int32(unix.ENOENT) {
		return errMetadata
	}
	return nil
}

const darwinProvenance = "com.apple.provenance"

func readDarwinProvenance(fd int) ([]byte, error) {
	var value [256]byte
	n, err := unix.Fgetxattr(fd, darwinProvenance, value[:])
	if errors.Is(err, unix.ENOATTR) {
		return nil, nil
	}
	if err != nil || n <= 0 || n > len(value) {
		return nil, errMetadata
	}
	return value[:n], nil
}

func checkStagedTextMetadata(original, staged int) error {
	if err := plainMetadata(staged); err != nil {
		return err
	}
	source, err := readDarwinProvenance(original)
	if err != nil || source == nil {
		// macOS may add its own provenance when creating the staged inode.
		return err
	}
	destination, err := readDarwinProvenance(staged)
	if err != nil || bytes.Equal(source, destination) {
		return err
	}
	calls, err := darwinMetadata()
	const copyFileXattr = 1 << 2
	if err != nil || calls.copyFile(int32(original), int32(staged), 0, copyFileXattr) != 0 || plainMetadata(staged) != nil {
		return errMetadata
	}
	destination, err = readDarwinProvenance(staged)
	if err != nil || !bytes.Equal(source, destination) {
		return errMetadata
	}
	return nil
}
