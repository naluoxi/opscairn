package fileaccess

import (
	"encoding/json"
	"io"

	"github.com/naluoxi/opscairn/proto/filemanagement"
)

func (s *Session) nativeUpload(filename string, source io.Reader, size int64, overwrite bool, version string) (int64, error) {
	if !validPath(filename) || filename == "" || size < 0 || size > MaxSize || len(version) > 8192 {
		return 0, ErrInvalid
	}
	if deadline, ok := s.ctx.Deadline(); ok {
		_ = s.native.SetDeadline(deadline)
	}
	request := filemanagement.Request{Operation: "upload", Path: filename, Size: size, Overwrite: overwrite, Version: version}
	if err := json.NewEncoder(s.native).Encode(request); err != nil {
		return 0, ErrUnconfirmed
	}
	decoder := json.NewDecoder(io.LimitReader(s.native, 64<<10))
	var response filemanagement.Response
	if err := decoder.Decode(&response); err != nil {
		return 0, ErrUnconfirmed
	}
	if response.Error != "" {
		_, _ = s.native.Write([]byte{1})
		err := nativeError(response.Error)
		if response.Error == "exists" {
			err = ErrExists
		}
		return 0, err
	}
	if !response.Ready {
		return 0, ErrUnconfirmed
	}
	count, err := io.CopyN(s.native, source, size)
	if err != nil {
		return count, ErrUnconfirmed
	}
	// Publication is permitted only after the complete HTTP body has been read.
	// Never forward an extra source byte as the protocol completion marker.
	var extra [1]byte
	n, err := io.ReadFull(source, extra[:])
	if n != 0 || err != io.EOF {
		return count, ErrUnconfirmed
	}
	if _, err := s.native.Write([]byte{filemanagement.UploadComplete}); err != nil {
		return count, ErrUnconfirmed
	}
	response = filemanagement.Response{}
	if err := decoder.Decode(&response); err != nil {
		return count, ErrUnconfirmed
	}
	_, _ = s.native.Write([]byte{1})
	if err := nativeError(response.Error); err != nil {
		if response.Error == "exists" {
			err = ErrExists
		}
		return count, err
	}
	if response.Ready || response.Size != size {
		return count, ErrUnconfirmed
	}
	return count, nil
}
