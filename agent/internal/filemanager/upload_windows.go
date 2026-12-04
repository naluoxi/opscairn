package filemanager

import (
	"errors"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/windows"
)

func localUploadPath(filename string) (string, error) {
	// The file browser uses /C:/... for the virtual drive hierarchy.
	filename = strings.TrimPrefix(filename, "/")
	if len(filename) < 4 || filename[1:3] != ":/" ||
		!strings.ContainsRune("abcdefghijklmnopqrstuvwxyzABCDEFGHIJKLMNOPQRSTUVWXYZ", rune(filename[0])) ||
		strings.ContainsAny(filename[3:], "\\:<>|\"?*\x00") ||
		path.Clean(filename) != filename || !filemanagement.ValidName(path.Base(filename)) {
		return "", errInvalid
	}
	for _, part := range strings.Split(filename[3:], "/") {
		// Prevent aliases produced by Win32's implicit trailing-dot/space
		// normalization and reserved DOS device names.
		if !filemanagement.ValidName(part) || strings.HasSuffix(part, ".") || strings.HasSuffix(part, " ") {
			return "", errInvalid
		}
	}
	local := filepath.FromSlash(filename)
	if !filepath.IsLocal(filename[3:]) {
		return "", errInvalid
	}
	return local, nil
}

func publishNewUpload(source, destination string) error {
	from, err := windows.UTF16PtrFromString(extendedUploadPath(source))
	if err != nil {
		return err
	}
	to, err := windows.UTF16PtrFromString(extendedUploadPath(destination))
	if err != nil {
		return err
	}
	err = windows.MoveFileEx(from, to, windows.MOVEFILE_WRITE_THROUGH)
	if errors.Is(err, windows.ERROR_ALREADY_EXISTS) || errors.Is(err, windows.ERROR_FILE_EXISTS) {
		return os.ErrExist
	}
	return err
}

// The staged and destination paths are absolute and have already been cleaned.
// Unlike os.File operations, MoveFileEx does not add the extended prefix for us.
func extendedUploadPath(filename string) string {
	switch {
	case strings.HasPrefix(filename, `\\?\`), strings.HasPrefix(filename, `\\.\`):
		return filename
	case strings.HasPrefix(filename, `\\`):
		return `\\?\UNC\` + filename[2:]
	default:
		return `\\?\` + filename
	}
}
