package filemanager

import (
	"path/filepath"
	"strings"

	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func localUploadPath(filename string) (string, error) {
	if !filepath.IsAbs(filename) || strings.ContainsRune(filename, 0) || !filemanagement.ValidName(filepath.Base(filename)) {
		return "", errInvalid
	}
	return filename, nil
}

func publishNewUpload(source, destination string) error {
	return unix.RenamexNp(source, destination, unix.RENAME_EXCL)
}
