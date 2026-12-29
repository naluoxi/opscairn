package filemanager

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/naluoxi/opscairn/agent/internal/textwrite"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/windows"
)

// Windows advertises file-text-v1, not Linux's complete management capability.
func Supported() bool { return false }

type windowsText struct {
	file, parent *os.File
	info         windows.ByHandleFileInformation
	security     *windows.SECURITY_DESCRIPTOR
	response     filemanagement.Response
}

func (f *windowsText) close() {
	if f.file != nil {
		f.file.Close()
	}
	f.parent.Close()
}

func windowsFileInfo(file *os.File) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	return info, err
}

func openWindowsFile(filename string, directory, writable bool) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(extendedUploadPath(filename))
	if err != nil {
		return nil, err
	}
	access := uint32(windows.GENERIC_READ | windows.READ_CONTROL)
	flags := uint32(windows.FILE_FLAG_OPEN_REPARSE_POINT)
	share := uint32(windows.FILE_SHARE_READ | windows.FILE_SHARE_DELETE)
	if directory {
		access = windows.FILE_READ_ATTRIBUTES
		flags |= windows.FILE_FLAG_BACKUP_SEMANTICS
		// Pin this resolved parent against rename until verification is complete.
		share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
	} else if writable {
		// Hold the same open file from the version check through the last write.
		// Deny competing writers, deletion and rename without truncating on open.
		access |= windows.GENERIC_WRITE
		share = windows.FILE_SHARE_READ
	}
	handle, err := windows.CreateFile(name, access, share, nil, windows.OPEN_EXISTING, flags, 0)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(handle), filename)
	info, err := windowsFileInfo(file)
	if err != nil || info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0) != directory {
		file.Close()
		return nil, errInvalid
	}
	return file, nil
}

const textSecurity = windows.OWNER_SECURITY_INFORMATION | windows.GROUP_SECURITY_INFORMATION | windows.DACL_SECURITY_INFORMATION

func normalizeWindowsSecurity(sd *windows.SECURITY_DESCRIPTOR) error {
	// Keep the windows-text-v1 version format independent of this bookkeeping
	// hint while retaining every ACE and the DACL protection flag.
	return sd.SetControl(windows.SE_DACL_AUTO_INHERITED, 0)
}

func readWindowsText(filename string, writable bool) (_ *windowsText, err error) {
	local, err := localUploadPath(filename)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(local))
	if err != nil {
		return nil, err
	}
	local = filepath.Join(parent, filepath.Base(local))
	parentFile, err := openWindowsFile(parent, true, false)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			parentFile.Close()
		}
	}()
	file, err := openWindowsFile(local, false, writable)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			file.Close()
		}
	}()
	before, err := windowsFileInfo(file)
	if err != nil {
		return nil, err
	}
	if uint64(before.FileSizeHigh)<<32|uint64(before.FileSizeLow) > filemanagement.MaxTextBytes {
		return nil, errText
	}
	security, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, textSecurity)
	if err != nil {
		return nil, err
	}
	if err := normalizeWindowsSecurity(security); err != nil {
		return nil, err
	}
	content, err := io.ReadAll(io.LimitReader(file, filemanagement.MaxTextBytes+1))
	if err != nil {
		return nil, err
	}
	if !filemanagement.ValidText(content) {
		return nil, errText
	}
	after, err := windowsFileInfo(file)
	if err != nil || !sameWindowsInfo(before, after) || uint64(len(content)) != uint64(after.FileSizeHigh)<<32|uint64(after.FileSizeLow) {
		return nil, errChanged
	}
	currentSecurity, err := windows.GetSecurityInfo(windows.Handle(file.Fd()), windows.SE_FILE_OBJECT, textSecurity)
	if err != nil {
		return nil, errChanged
	}
	if err := normalizeWindowsSecurity(currentSecurity); err != nil || security.String() != currentSecurity.String() {
		return nil, errChanged
	}
	selected, err := os.Lstat(local)
	opened, statErr := file.Stat()
	if err != nil || statErr != nil || !selected.Mode().IsRegular() || !os.SameFile(selected, opened) {
		return nil, errChanged
	}
	parentInfo, err := windowsFileInfo(parentFile)
	if err != nil {
		return nil, err
	}
	// Access time is excluded: simply reading can update it. Security, file ID,
	// parent ID, size, attributes, creation/write times and bytes form the version.
	facts := struct {
		Path                                string
		Info                                windows.ByHandleFileInformation
		ParentVolume, ParentHigh, ParentLow uint32
		Security                            string
	}{strings.ToLower(local), after, parentInfo.VolumeSerialNumber, parentInfo.FileIndexHigh, parentInfo.FileIndexLow, security.String()}
	facts.Info.LastAccessTime = windows.Filetime{}
	encoded, _ := json.Marshal(facts)
	digest := sha256.New()
	digest.Write(encoded)
	digest.Write([]byte{0})
	digest.Write(content)
	response := filemanagement.Response{Path: "/" + filepath.ToSlash(local), Version: "windows-text-v1:" + hex.EncodeToString(digest.Sum(nil)), Content: string(content), Size: int64(len(content))}
	return &windowsText{file: file, parent: parentFile, info: after, security: security, response: response}, nil
}

func sameWindowsInfo(a, b windows.ByHandleFileInformation) bool {
	a.LastAccessTime, b.LastAccessTime = windows.Filetime{}, windows.Filetime{}
	return a == b
}

// Reject streams outside the bounded text baseline.
func plainWindowsStreams(file *os.File) error {
	var storage [2048]uint64
	buffer := unsafe.Slice((*byte)(unsafe.Pointer(&storage[0])), len(storage)*8)
	if err := windows.GetFileInformationByHandleEx(windows.Handle(file.Fd()), windows.FileStreamInfo, &buffer[0], uint32(len(buffer))); err != nil {
		return errors.Join(errMetadata, err)
	}
	for offset := uint32(0); ; {
		if offset > uint32(len(buffer))-24 {
			return errMetadata
		}
		entry := (*struct {
			Next, NameBytes  uint32
			Size, Allocation int64
		})(unsafe.Pointer(&buffer[offset]))
		if entry.NameBytes%2 != 0 || entry.NameBytes > uint32(len(buffer))-offset-24 {
			return errMetadata
		}
		name := unsafe.Slice((*uint16)(unsafe.Pointer(&buffer[offset+24])), entry.NameBytes/2)
		if windows.UTF16ToString(name) != "::$DATA" {
			return fmt.Errorf("%w: alternate stream %q", errMetadata, windows.UTF16ToString(name))
		}
		if entry.Next == 0 {
			return nil
		}
		if entry.Next < 24 || entry.Next > uint32(len(buffer))-offset {
			return errMetadata
		}
		offset += entry.Next
	}
}

func (m *Manager) Handle(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if request.Operation != "read_text" && request.Operation != "save_text" {
		return filemanagement.Response{}, errUnsupported
	}
	if request.NewName != "" || request.Permissions != 0 || request.Overwrite || request.Size != 0 {
		return filemanagement.Response{}, errInvalid
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	local, err := localUploadPath(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(local))
	if err != nil {
		return filemanagement.Response{}, err
	}
	// Queue reads behind our own writer instead of failing with a sharing violation.
	unlock, err := m.lock(ctx, strings.ToLower(filepath.Join(parent, filepath.Base(local))))
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer unlock()
	original, err := readWindowsText(request.Path, request.Operation == "save_text")
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer original.close()
	if request.Operation == "read_text" {
		return original.response, nil
	}
	return original.save(ctx, request)
}

func (f *windowsText) save(ctx context.Context, request filemanagement.Request) (filemanagement.Response, error) {
	if request.Version == "" || request.Version != f.response.Version {
		return filemanagement.Response{}, errChanged
	}
	if !filemanagement.ValidText([]byte(request.Content)) {
		return filemanagement.Response{}, errText
	}
	if f.info.NumberOfLinks != 1 || f.info.FileAttributes&(windows.FILE_ATTRIBUTE_ENCRYPTED|windows.FILE_ATTRIBUTE_COMPRESSED|windows.FILE_ATTRIBUTE_SPARSE_FILE|windows.FILE_ATTRIBUTE_OFFLINE) != 0 {
		return filemanagement.Response{}, errMetadata
	}
	if f.info.FileAttributes&windows.FILE_ATTRIBUTE_READONLY != 0 {
		return filemanagement.Response{}, os.ErrPermission
	}
	if err := plainWindowsStreams(f.file); err != nil {
		return filemanagement.Response{}, err
	}
	if f.response.Content == request.Content {
		return f.response, nil
	}
	if err := textwrite.Rewrite(ctx, f.file, f.response.Content, request.Content); err != nil {
		return filemanagement.Response{}, textSaveError(err)
	}
	// Windows can defer the last-write timestamp until the writer closes.
	// Reopen to return a version that matches a subsequent read.
	err := f.file.Close()
	f.file = nil
	if err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	after, err := readWindowsText(f.response.Path, false)
	if err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	defer after.close()
	if !sameWindowsTarget(f.info, after.info) || after.response.Content != request.Content || after.security.String() != f.security.String() {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return after.response, nil
}

func sameWindowsTarget(before, after windows.ByHandleFileInformation) bool {
	// A write can set ARCHIVE and clear NORMAL (no other attributes set).
	const mutable = windows.FILE_ATTRIBUTE_ARCHIVE | windows.FILE_ATTRIBUTE_NORMAL
	return before.VolumeSerialNumber == after.VolumeSerialNumber &&
		before.FileIndexHigh == after.FileIndexHigh && before.FileIndexLow == after.FileIndexLow &&
		before.CreationTime == after.CreationTime && before.NumberOfLinks == after.NumberOfLinks &&
		before.FileAttributes&^mutable == after.FileAttributes&^mutable
}
