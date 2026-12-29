package aifile

import "github.com/naluoxi/opscairn/agent/internal/filemeta"

func supportedEditMetadata(fd int) error {
	extended, err := filemeta.HasExtended(fd)
	if err != nil {
		return failure("file_metadata_unverified")
	}
	if extended {
		return failure("file_metadata_unsupported")
	}
	return nil
}

func supportedStagedMetadata(fd int) error { return supportedEditMetadata(fd) }
