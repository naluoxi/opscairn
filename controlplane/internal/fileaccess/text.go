package fileaccess

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"io"
	"os"
	"path"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/pkg/sftp"
)

const MaxTextSize int64 = 1 << 20

var ErrText = errors.New("仅支持不超过 1 MiB 的 UTF-8 文本，不支持二进制或自动转码")
var ErrChanged = errors.New("文件已变化，请重新打开后再操作")

type TextFile struct {
	Path    string     `json:"path"`
	Content string     `json:"content"`
	Version string     `json:"version"`
	Size    idgen.Long `json:"size"`
}

func validText(content []byte) bool { return filemanagement.ValidText(content) }

func sameFileFacts(left, right os.FileInfo) bool {
	if left.Mode() != right.Mode() || left.Size() != right.Size() || !left.ModTime().Equal(right.ModTime()) {
		return false
	}
	a, aOK := left.Sys().(*sftp.FileStat)
	b, bOK := right.Sys().(*sftp.FileStat)
	return aOK && bOK && a.UID == b.UID && a.GID == b.GID
}

// ReadText is a bounded, non-following-leaf read. The version is computed from
// actual bytes and SFTP-visible facts, scoped to actor and selected connection.
// SFTP does not expose inode, ACL or xattr identity; this is not a native CAS.
func (s *Session) ReadText(filename string) (*TextFile, error) {
	if s.native != nil {
		result, err := s.nativeRequest(filemanagement.Request{Operation: "read_text", Path: filename})
		if err != nil {
			return nil, err
		}
		return &TextFile{Path: result.Path, Content: result.Content, Version: result.Version, Size: idgen.Long(result.Size)}, nil
	}
	if !validPath(filename) || filename == "" || path.Base(filename) == "." || path.Base(filename) == "/" {
		return nil, ErrInvalid
	}
	parent, err := s.Client.RealPath(path.Dir(filename))
	if err != nil {
		return nil, err
	}
	canonical := path.Join(parent, path.Base(filename))
	before, err := s.Client.Lstat(canonical)
	if err != nil {
		return nil, err
	}
	if !before.Mode().IsRegular() {
		return nil, ErrInvalid
	}
	if before.Size() > MaxTextSize {
		return nil, ErrText
	}
	file, err := s.Client.Open(canonical)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	opened, err := file.Stat()
	if err != nil {
		return nil, err
	}
	if !opened.Mode().IsRegular() || !sameFileFacts(before, opened) {
		return nil, ErrChanged
	}
	content, err := io.ReadAll(io.LimitReader(file, MaxTextSize+1))
	if err != nil {
		return nil, err
	}
	after, err := file.Stat()
	if err != nil {
		return nil, err
	}
	linked, err := s.Client.Lstat(canonical)
	if err != nil {
		return nil, err
	}
	if !sameFileFacts(opened, after) || !sameFileFacts(opened, linked) || int64(len(content)) != opened.Size() {
		return nil, ErrChanged
	}
	if !validText(content) {
		return nil, ErrText
	}
	if err := s.ctx.Err(); err != nil {
		return nil, err
	}
	facts := struct {
		Actor      idgen.ID
		Host       idgen.ID
		Connection idgen.ID
		Credential idgen.ID
		Agent      string
		Path       string
		Mode       uint32
		UID, GID   uint32
		Modified   int64
	}{Host: s.target.Host, Connection: s.target.Connection, Credential: s.target.auditDetail.CredentialID, Agent: s.target.Agent, Path: canonical, Mode: uint32(opened.Mode()), Modified: opened.ModTime().UnixNano()}
	if s.actor != nil {
		facts.Actor = s.actor.ID
	}
	if stat, ok := opened.Sys().(*sftp.FileStat); ok {
		facts.UID, facts.GID = stat.UID, stat.GID
	}
	encoded, err := json.Marshal(facts)
	if err != nil {
		return nil, err
	}
	digest := sha256.New()
	_, _ = digest.Write(encoded)
	_, _ = digest.Write([]byte{0})
	_, _ = digest.Write(content)
	return &TextFile{Path: canonical, Content: string(content), Version: hex.EncodeToString(digest.Sum(nil)), Size: idgen.Long(len(content))}, nil
}
