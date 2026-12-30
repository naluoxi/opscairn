// Package ailibrary stores authenticated ciphertext outside user-accessible volumes.
// A file is published only after the complete stream is durable and its metadata commits.
package ailibrary

import (
	"bufio"
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/credential"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/tink-crypto/tink-go/v2/streamingaead/subtle"
)

var (
	ErrQuota      = errors.New("library quota exceeded")
	ErrTooLarge   = errors.New("library file too large")
	ErrInvalid    = errors.New("invalid library file")
	unsafeName    = regexp.MustCompile(`[\p{Cc}\p{Cf}\p{Zl}\p{Zp}\\/]`)
	extension     = regexp.MustCompile(`\.[a-zA-Z0-9]{1,16}$`)
	objectPattern = regexp.MustCompile(`^[0-9a-f]{32}$`)
)

type Store struct {
	db    *sql.DB
	ids   *idgen.Generator
	vault *credential.Vault
	root  string
}

func New(db *sql.DB, ids *idgen.Generator, vault *credential.Vault, root string) *Store {
	return &Store{db: db, ids: ids, vault: vault, root: root}
}

type File struct {
	ID                idgen.ID   `json:"id"`
	Name              string     `json:"name"`
	Size              int64      `json:"size_bytes"`
	MediaType         string     `json:"media_type"`
	Source            string     `json:"source"`
	CreatedAt         time.Time  `json:"created_at"`
	ExpiresAt         *time.Time `json:"expires_at,omitempty"`
	ConversationID    idgen.ID   `json:"conversation_id,omitempty"`
	ConversationTitle string     `json:"conversation_title,omitempty"`
	TurnID            idgen.ID   `json:"turn_id,omitempty"`
	Deleted           bool       `json:"deleted,omitempty"`
	OriginHost        idgen.ID   `json:"-"`
	Kind              string     `json:"-"`
	owner             idgen.ID
	object            string
	wrapped           []byte
}

func validName(name string) bool {
	return name != "." && name != ".." && strings.TrimSpace(name) != "" && len(name) <= 255 && utf8.ValidString(name) && !unsafeName.MatchString(name)
}

func (f File) binding() string { return fmt.Sprintf("ai-library:v1:%d:%d", f.owner, f.ID) }

func (s *Store) remove(object string) error {
	if !objectPattern.MatchString(object) {
		return ErrInvalid
	}
	err := os.Remove(filepath.Join(s.root, object+".enc"))
	if err == nil || errors.Is(err, os.ErrNotExist) {
		s.published(object)
		return nil
	}
	return err
}

func (s *Store) encrypt(ctx context.Context, f *File, body io.Reader) (err error) {
	if s == nil || s.vault == nil || !filepath.IsAbs(s.root) {
		return credential.ErrUnavailable
	}
	if !validName(f.Name) {
		f.Name = fmt.Sprintf("workspace-%d%s", f.ID, extension.FindString(f.Name))
	}
	if err = os.MkdirAll(s.root, 0700); err != nil {
		return err
	}
	var name [16]byte
	var key [32]byte
	defer clear(key[:])
	if _, err = rand.Read(name[:]); err != nil {
		return err
	}
	if _, err = rand.Read(key[:]); err != nil {
		return err
	}
	f.object = hex.EncodeToString(name[:])
	f.wrapped = s.vault.Seal(f.binding(), key[:])
	marker, err := os.OpenFile(filepath.Join(s.root, f.object+".pending"), os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return err
	}
	if err = marker.Close(); err != nil {
		s.published(f.object)
		return err
	}
	file, err := os.OpenFile(filepath.Join(s.root, f.object+".enc"), os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0600)
	if err != nil {
		s.published(f.object)
		return err
	}
	defer func() {
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = s.remove(f.object)
		}
	}()
	stream, err := subtle.NewAESGCMHKDF(key[:], "SHA256", 32, 1<<20, 0)
	if err != nil {
		return err
	}
	writer, err := stream.NewEncryptingWriter(file, []byte(f.binding()))
	if err != nil {
		return err
	}
	reader := bufio.NewReader(io.LimitReader(body, f.Size+1))
	head, err := reader.Peek(512)
	if err != nil && !errors.Is(err, io.EOF) {
		return err
	}
	if f.MediaType == "" {
		f.MediaType = http.DetectContentType(head)
	}
	n, err := io.Copy(writer, reader)
	if err != nil {
		return err
	}
	if n != f.Size {
		return ErrInvalid
	}
	if err = ctx.Err(); err != nil {
		return err
	}
	if err = writer.Close(); err != nil {
		return err
	}
	if err = file.Sync(); err != nil {
		return err
	}
	dir, err := os.Open(s.root)
	if err != nil {
		return err
	}
	defer dir.Close()
	return dir.Sync()
}

type readCloser struct {
	io.Reader
	io.Closer
}

func (s *Store) Reader(f File) (io.ReadCloser, error) {
	if f.Deleted || !objectPattern.MatchString(f.object) {
		return nil, authz.ErrNotFound
	}
	key, err := s.vault.Open(f.binding(), f.wrapped)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	stream, err := subtle.NewAESGCMHKDF(key, "SHA256", 32, 1<<20, 0)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(filepath.Join(s.root, f.object+".enc"))
	if err != nil {
		return nil, err
	}
	r, err := stream.NewDecryptingReader(file, []byte(f.binding()))
	if err != nil {
		file.Close()
		return nil, err
	}
	// Authenticate the first segment before callers commit a successful
	// download response. Subsequent segments remain streamed.
	buffered := bufio.NewReader(r)
	_, err = buffered.Peek(1)
	if f.Size == 0 && errors.Is(err, io.EOF) {
		return readCloser{buffered, file}, nil
	}
	if err != nil || f.Size == 0 {
		file.Close()
		if err == nil || errors.Is(err, io.EOF) {
			err = ErrInvalid
		}
		return nil, err
	}
	return readCloser{buffered, file}, nil
}

// A marker spans the filesystem write and the SQL commit. Only the exclusive
// Panel startup may reconcile all markers, never a concurrent request.
func (s *Store) published(object string) {
	_ = os.Remove(filepath.Join(s.root, object+".pending"))
}

func (s *Store) Recover(ctx context.Context) error {
	entries, err := os.ReadDir(s.root)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		object, ok := strings.CutSuffix(entry.Name(), ".pending")
		if !ok || !objectPattern.MatchString(object) {
			continue
		}
		var kept bool
		if err = s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT FROM ai_library_files WHERE object_name=$1)", object).Scan(&kept); err != nil {
			return err
		}
		if !kept {
			if err = s.remove(object); err != nil {
				return err
			}
		}
		s.published(object)
	}
	return nil
}

// PendingImages follows a legacy inline image request through the outer turn
// transaction. An interrupted or ambiguous commit is resolved at next startup.
type PendingImages struct{ objects []string }

func (s *Store) FinishImages(p *PendingImages, committed bool) {
	for _, object := range p.objects {
		if committed {
			s.published(object)
		} else {
			_ = s.remove(object)
		}
	}
}
