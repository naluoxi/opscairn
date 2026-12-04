package filemanager

import (
	"context"
	"crypto/rand"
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

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/windows"
)

// Windows advertises file-text-v1, not Linux's complete management capability.
func Supported() bool { return false }

var replaceWindowsFile = windows.NewLazySystemDLL("kernel32.dll").NewProc("ReplaceFileW")

type windowsText struct {
	file, parent *os.File
	path         string
	info         windows.ByHandleFileInformation
	security     *windows.SECURITY_DESCRIPTOR
	response     filemanagement.Response
}

func (f *windowsText) close() {
	f.file.Close()
	f.parent.Close()
}

func windowsFileInfo(file *os.File) (windows.ByHandleFileInformation, error) {
	var info windows.ByHandleFileInformation
	err := windows.GetFileInformationByHandle(windows.Handle(file.Fd()), &info)
	return info, err
}

func openWindowsFile(filename string, directory bool) (*os.File, error) {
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
		// Pin this resolved parent against rename while reading/staging.
		share = windows.FILE_SHARE_READ | windows.FILE_SHARE_WRITE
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
	// ReplaceFile can set this bookkeeping hint while preserving every ACE and
	// DACL protection flag. It does not change effective access or inheritance.
	return sd.SetControl(windows.SE_DACL_AUTO_INHERITED, 0)
}

func readWindowsText(filename string) (_ *windowsText, err error) {
	local, err := localUploadPath(filename)
	if err != nil {
		return nil, err
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(local))
	if err != nil {
		return nil, err
	}
	local = filepath.Join(parent, filepath.Base(local))
	parentFile, err := openWindowsFile(parent, true)
	if err != nil {
		return nil, err
	}
	defer func() {
		if err != nil {
			parentFile.Close()
		}
	}()
	file, err := openWindowsFile(local, false)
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
	return &windowsText{file: file, parent: parentFile, path: local, info: after, security: security, response: response}, nil
}

func sameWindowsInfo(a, b windows.ByHandleFileInformation) bool {
	a.LastAccessTime, b.LastAccessTime = windows.Filetime{}, windows.Filetime{}
	return a == b
}

// Reject streams we cannot include in the bounded text baseline, rather than
// replacing a file while ignoring a concurrently changed alternate stream.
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
	if request.Operation == "save_text" {
		unlock, err := m.lock(ctx, strings.ToLower(filepath.Join(parent, filepath.Base(local))))
		if err != nil {
			return filemanagement.Response{}, err
		}
		defer unlock()
	}
	original, err := readWindowsText(request.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	defer original.close()
	if request.Operation == "read_text" {
		return original.response, nil
	}
	return original.save(ctx, request)
}

func createWindowsTextStage(parent string) (*os.File, error) {
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	private, err := windows.SecurityDescriptorFromString("D:P(A;;FA;;;SY)(A;;FA;;;" + user.User.Sid.String() + ")")
	if err != nil {
		return nil, err
	}
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, err
	}
	path := filepath.Join(parent, ".opscairn-edit-"+hex.EncodeToString(nonce[:]))
	name, _ := windows.UTF16PtrFromString(extendedUploadPath(path))
	security := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: private}
	handle, err := windows.CreateFile(name, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, 0, &security, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(handle), path), nil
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
	stage, err := createWindowsTextStage(filepath.Dir(f.path))
	if err != nil {
		return filemanagement.Response{}, err
	}
	keepStage := false
	defer func() {
		stage.Close()
		if !keepStage {
			os.Remove(stage.Name())
		}
	}()
	if _, err := io.WriteString(stage, request.Content); err != nil {
		return filemanagement.Response{}, err
	}
	owner, _, err := f.security.Owner()
	if err != nil {
		return filemanagement.Response{}, errMetadata
	}
	group, _, err := f.security.Group()
	if err != nil {
		return filemanagement.Response{}, errMetadata
	}
	// Do not enable privileges or relax ACLs. An account unable to restore the
	// original owner/group fails before publication. ReplaceFile merges DACLs.
	if err := windows.SetSecurityInfo(windows.Handle(stage.Fd()), windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.GROUP_SECURITY_INFORMATION, owner, group, nil, nil); err != nil {
		return filemanagement.Response{}, fmt.Errorf("restore owner/group: %w", err)
	}
	if err := stage.Sync(); err != nil {
		return filemanagement.Response{}, err
	}
	if err := stage.Close(); err != nil {
		return filemanagement.Response{}, err
	}
	name, _ := windows.UTF16PtrFromString(extendedUploadPath(stage.Name()))
	if err := windows.SetFileAttributes(name, f.info.FileAttributes); err != nil {
		return filemanagement.Response{}, err
	}
	before, err := readWindowsText(f.response.Path)
	if err != nil {
		return filemanagement.Response{}, err
	}
	unchanged := before.response.Version == request.Version
	before.close()
	if !unchanged {
		return filemanagement.Response{}, errChanged
	}
	if err := ctx.Err(); err != nil {
		return filemanagement.Response{}, err
	}
	target, _ := windows.UTF16PtrFromString(extendedUploadPath(f.path))
	backupName := stage.Name() + ".backup"
	backup, _ := windows.UTF16PtrFromString(extendedUploadPath(backupName))
	// No IGNORE_ACL_ERRORS / IGNORE_MERGE_ERRORS and no truncate/delete fallback.
	ok, _, replaceErr := replaceWindowsFile.Call(uintptr(unsafe.Pointer(target)), uintptr(unsafe.Pointer(name)), uintptr(unsafe.Pointer(backup)), 0, 0, 0)
	if ok == 0 {
		// Windows documents these errors as potentially moving/removing the old
		// name. Retain the stage for investigation; never retry or roll back.
		if errors.Is(replaceErr, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT) || errors.Is(replaceErr, windows.ERROR_UNABLE_TO_MOVE_REPLACEMENT_2) {
			keepStage = true
			return filemanagement.Response{}, operationError("unconfirmed")
		}
		return filemanagement.Response{}, replaceErr
	}
	after, err := readWindowsText(f.response.Path)
	if err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	defer after.close()
	if after.response.Content != request.Content || after.security.String() != f.security.String() || after.info.FileAttributes != f.info.FileAttributes || after.info.CreationTime != f.info.CreationTime {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	if err := os.Remove(backupName); err != nil {
		return filemanagement.Response{}, operationError("unconfirmed")
	}
	return after.response, nil
}
