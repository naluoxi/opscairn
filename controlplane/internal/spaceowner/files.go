package spaceowner

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode"

	smb2 "github.com/hirochachacha/go-smb2/v2"
	"github.com/hirochachacha/go-smb2/v2/auth"
	"github.com/hirochachacha/go-smb2/v2/x/protocol"
	"github.com/hirochachacha/go-smb2/v2/x/wire"
)

func cleanPath(filename string, allowRoot bool) (string, error) {
	if len(filename) > 4096 || strings.ContainsAny(filename, "\\:\x00") {
		return "", ErrInvalid
	}
	filename = strings.Trim(filename, "/")
	if filename == "" {
		if allowRoot {
			return "", nil
		}
		return "", ErrInvalid
	}
	for _, component := range strings.Split(filename, "/") {
		if component == "" || component == "." || component == ".." || len(component) > 255 {
			return "", ErrInvalid
		}
		for _, character := range component {
			if unicode.IsControl(character) {
				return "", ErrInvalid
			}
		}
	}
	return filename, nil
}

func fileError(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, os.ErrNotExist) {
		return ErrNotFound
	}
	if errors.Is(err, os.ErrExist) {
		return ErrExists
	}
	var response *protocol.ResponseError
	if errors.As(err, &response) {
		switch response.Code {
		case 0xc000007f, 0xc0000044: // STATUS_DISK_FULL, STATUS_QUOTA_EXCEEDED
			return ErrNoSpace
		case 0xc0000043, 0xc0000101: // sharing violation, directory not empty
			return ErrConflict
		}
	}
	return ErrUnavailable
}

type fixedTransport struct{ conn net.Conn }

func (t fixedTransport) Dial(context.Context, string) (smb2.Transport, error) {
	return smb2.NewTransport(t.conn), nil
}

type fileSession struct {
	ctx     context.Context
	cancel  context.CancelFunc
	share   *smb2.Share
	session *smb2.Session
	conn    net.Conn
	lease   Lease
	owner   *Service
	untrack func()
	stop    func() bool
	once    sync.Once
}

func (s *Service) openFiles(ctx context.Context, userKey string) (_ *fileSession, result error) {
	if !validKey.MatchString(userKey) {
		return nil, ErrInvalid
	}
	select {
	case s.fileSlots <- struct{}{}:
	default:
		return nil, ErrUnavailable
	}
	slotTransferred := false
	defer func() {
		if result != nil && !slotTransferred {
			<-s.fileSlots
		}
	}()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Minute)
	defer func() {
		if result != nil {
			cancel()
		}
	}()
	var nonce [16]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		return nil, ErrUnavailable
	}
	lease, err := s.acquire(ctx, userKey, "web_"+hex.EncodeToString(nonce[:]), s.now().Add(31*time.Minute), true)
	if err != nil {
		return nil, err
	}
	f := &fileSession{ctx: ctx, cancel: cancel, owner: s, lease: lease}
	slotTransferred = true
	defer func() {
		if result != nil {
			f.close()
		}
	}()
	f.conn, err = (&net.Dialer{Timeout: 10 * time.Second}).DialContext(ctx, "tcp", s.address)
	if err != nil {
		return nil, ErrUnavailable
	}
	f.stop = context.AfterFunc(ctx, func() { _ = f.conn.Close() })
	f.untrack, err = s.trackFlow(userKey, lease.LeaseID, f.conn)
	if err != nil {
		return nil, err
	}
	dialer := smb2.Dialer{Credentials: auth.NTLMCredential{User: lease.Username, Password: lease.Password}, TransportDialer: fixedTransport{conn: f.conn}, RequireMessageSigning: true}
	f.session, err = dialer.Dial(ctx, "localhost")
	if err != nil {
		return nil, fileError(err)
	}
	f.share, err = f.session.Mount(ctx, lease.Share)
	if err != nil {
		return nil, fileError(err)
	}
	return f, nil
}

func (f *fileSession) close() {
	f.once.Do(func() {
		f.cancel()
		if f.stop != nil {
			f.stop()
		}
		if f.conn != nil {
			_ = f.conn.Close()
		}
		if f.session != nil {
			_ = f.session.Close()
		}
		if f.untrack != nil {
			f.untrack()
		}
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = f.owner.Release(cleanup, f.lease.UserKey, f.lease.LeaseID)
		<-f.owner.fileSlots
	})
}

func entryFor(filename string, info os.FileInfo) Entry {
	e := Entry{Name: info.Name(), Path: "/" + strings.Trim(filename, "/"), Size: info.Size(), Directory: info.IsDir(), Modified: info.ModTime()}
	if key := fileIdentity(info); key != "" {
		signature := key
		if !info.IsDir() {
			stat := info.(*smb2.FileStat)
			signature = fmt.Sprintf("%s:%d:%d:%d", key, info.Size(), info.ModTime().UnixNano(), stat.ChangeTime.UnixNano())
		}
		e.Version = fmt.Sprintf("%x", sha256.Sum256([]byte(signature)))
	}
	return e
}

// QFid on a handle and FileId on a directory entry refer to the same
// disk file on this user's share. Never substitute its path or size.
func fileIdentity(info os.FileInfo) string {
	stat, ok := info.(*smb2.FileStat)
	if !ok || stat.FileId == 0 || stat.FileId == ^uint64(0) || stat.CreationTime.IsZero() {
		return ""
	}
	return fmt.Sprintf("%x-%x", stat.FileId, stat.CreationTime.UnixNano())
}

type originStore interface {
	saveOrigin(user, diskID, staged string, host int64) error
	readOrigin(user, diskID, filename string) (int64, error)
}

// The private SMB share is configured to reject symlinks. Verify the type of
// each path component as well, including the directory used for a picker.
func (f *fileSession) checkPath(filename string, directory bool) error {
	for current := filename; current != "" && current != "."; current = path.Dir(current) {
		info, err := f.share.Lstat(f.ctx, path.Join("files", current))
		if err != nil {
			return fileError(err)
		}
		if info.Mode()&os.ModeSymlink != 0 || (directory || current != filename) && !info.IsDir() {
			return ErrConflict
		}
	}
	return nil
}

func (s *Service) List(ctx context.Context, userKey, filename string) ([]Entry, error) {
	filename, err := cleanPath(filename, true)
	if err != nil {
		return nil, err
	}
	f, err := s.openFiles(ctx, userKey)
	if err != nil {
		return nil, err
	}
	defer f.close()
	if err := f.checkPath(filename, true); err != nil {
		return nil, err
	}
	dir, err := f.share.Open(f.ctx, path.Join("files", filename))
	if err != nil {
		return nil, fileError(err)
	}
	defer dir.Close(f.ctx)
	infos, err := dir.Readdir(f.ctx, MaxEntries+1)
	if err != nil && !errors.Is(err, io.EOF) {
		return nil, fileError(err)
	}
	if len(infos) > MaxEntries {
		return nil, ErrInvalid
	}
	entries := make([]Entry, 0, len(infos))
	for _, info := range infos {
		if info.Mode().IsRegular() || info.IsDir() {
			entries = append(entries, entryFor(path.Join(filename, info.Name()), info))
		}
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name < entries[j].Name })
	return entries, nil
}

// renameUpload is the only low-level protocol use. Pin the dependency because
// x/protocol is experimental. Both publication modes are single SMB renames.
func renameUpload(ctx context.Context, share *smb2.Share, source, destination string, overwrite bool) error {
	replace := uint8(0)
	if overwrite {
		replace = 1
	}
	request := share.Request().Create(strings.ReplaceAll(source, "/", "\\"), wire.DELETE, wire.FILE_OPEN, wire.FILE_OPEN_REPARSE_POINT, wire.FILE_ATTRIBUTE_NORMAL)
	request.SetInfo(wire.SMB2_0_INFO_FILE, wire.FileRenameInformation, 0, &wire.FileRenameInformationType2Encoder{ReplaceIfExists: replace, FileName: strings.ReplaceAll(destination, "/", "\\")}).Close()
	response, err := request.Do(ctx)
	if err != nil {
		mapped := fileError(err)
		if overwrite && errors.Is(mapped, ErrExists) {
			return ErrConflict
		}
		return mapped
	}
	response.Close()
	return nil
}

func receiveUpload(writer io.Writer, reader io.Reader, size, budget int64) (int64, error) {
	written, err := io.CopyN(writer, reader, budget)
	if err != nil && !(size < 0 && errors.Is(err, io.EOF)) {
		if errors.Is(err, io.EOF) {
			return written, ErrInvalid
		}
		return written, fileError(err)
	}
	if size >= 0 && written != size {
		return written, ErrInvalid
	}
	if err == nil {
		var extra [1]byte
		n, probeErr := io.ReadFull(reader, extra[:])
		if n > 0 {
			if size < 0 {
				return written, ErrNoSpace
			}
			return written, ErrInvalid
		}
		if probeErr != io.EOF {
			return written, ErrUnavailable
		}
	}
	return written, nil
}

func (s *Service) Upload(ctx context.Context, userKey, filename string, overwrite bool, size int64, reader io.Reader) (Entry, error) {
	return s.UploadFromAsset(ctx, userKey, filename, overwrite, size, reader, 0)
}

func (s *Service) UploadFromAsset(ctx context.Context, userKey, filename string, overwrite bool, size int64, reader io.Reader, origin int64) (Entry, error) {
	filename, err := cleanPath(filename, false)
	if err != nil || origin < 0 || size < -1 || size > MaxCapacity || reader == nil {
		return Entry{}, ErrInvalid
	}
	budget, release, err := s.reserveUpload(ctx, userKey, size)
	if err != nil {
		return Entry{}, err
	}
	defer release()
	f, err := s.openFiles(ctx, userKey)
	if err != nil {
		return Entry{}, err
	}
	defer f.close()
	destination := path.Join("files", filename)
	if info, err := f.share.Lstat(f.ctx, destination); err == nil {
		if !overwrite {
			return Entry{}, ErrExists
		}
		if !info.Mode().IsRegular() {
			return Entry{}, ErrConflict
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return Entry{}, fileError(err)
	}
	// uploads is outside native leases' exported files/ root, on the same FS.
	temp := path.Join("uploads", f.lease.LeaseID)
	file, err := f.share.OpenFile(f.ctx, temp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err != nil {
		return Entry{}, fileError(err)
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = file.Close(cleanup)
		_ = f.share.Remove(cleanup, temp)
	}()
	written, err := receiveUpload(file.WithContext(f.ctx), reader, size, budget)
	if err != nil {
		return Entry{}, err
	}
	if err := file.Sync(f.ctx); err != nil {
		return Entry{}, fileError(err)
	}
	if err := file.Close(f.ctx); err != nil {
		return Entry{}, fileError(err)
	}
	var staged string
	if origin > 0 {
		info, err := f.share.Lstat(f.ctx, temp)
		store, ok := s.backend.(originStore)
		if err != nil || !ok {
			return Entry{}, ErrUnavailable
		}
		staged = fileIdentity(info)
		if staged == "" || store.saveOrigin(userKey, fmt.Sprintf("%x", info.(*smb2.FileStat).FileId), temp, origin) != nil {
			return Entry{}, ErrUnavailable
		}
	}
	if err := renameUpload(f.ctx, f.share, temp, destination, overwrite); err != nil {
		return Entry{}, err
	}
	info, err := f.share.Lstat(f.ctx, destination)
	if err != nil || !info.Mode().IsRegular() || info.Size() != written || staged != "" && fileIdentity(info) != staged {
		return Entry{}, ErrUnavailable // Published, but the final result is unconfirmed.
	}
	entry := entryFor(filename, info)
	entry.OriginHost = origin
	return entry, nil
}

type download struct {
	verify    func() error
	remaining int64
	reader    io.ReadCloser
	files     *fileSession
}

func (d *download) Read(p []byte) (int, error) {
	n, err := d.reader.Read(p)
	if d.verify != nil {
		d.remaining -= int64(n)
		if d.remaining <= 0 {
			if verifyErr := d.verify(); verifyErr != nil {
				return 0, verifyErr
			}
			d.verify = nil
		}
	}
	return n, err
}
func (d *download) Close() error {
	err := d.reader.Close()
	d.files.close()
	return err
}

func (s *Service) Download(ctx context.Context, userKey, filename string) (io.ReadCloser, Entry, error) {
	return s.DownloadVersion(ctx, userKey, filename, "")
}

func (s *Service) DownloadVersion(ctx context.Context, userKey, filename, version string) (io.ReadCloser, Entry, error) {
	filename, err := cleanPath(filename, false)
	if err != nil {
		return nil, Entry{}, err
	}
	f, err := s.openFiles(ctx, userKey)
	if err != nil {
		return nil, Entry{}, err
	}
	if version != "" {
		if err := f.checkPath(filename, false); err != nil {
			f.close()
			return nil, Entry{}, err
		}
	}

	file, err := f.share.Open(f.ctx, path.Join("files", filename))
	if err != nil {
		f.close()
		return nil, Entry{}, fileError(err)
	}
	info, err := file.Stat(f.ctx)
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close(f.ctx)
		f.close()
		return nil, Entry{}, ErrInvalid
	}
	entry := entryFor(filename, info)
	if store, ok := s.backend.(originStore); ok && entry.Version != "" {
		entry.OriginHost, err = store.readOrigin(userKey, fmt.Sprintf("%x", info.(*smb2.FileStat).FileId), path.Join("files", filename))
		if err != nil {
			file.Close(f.ctx)
			f.close()
			return nil, Entry{}, err
		}
	}
	stream := &download{reader: file.WithContext(f.ctx), files: f}
	if version != "" {
		if entry.Version != version {
			stream.Close()
			return nil, Entry{}, ErrConflict
		}
		stream.remaining = entry.Size
		stream.verify = func() error {
			current, err := file.Stat(f.ctx)
			if err != nil || entryFor(filename, current).Version != version {
				return ErrConflict
			}
			return nil
		}
	}
	return stream, entry, nil
}

func (s *Service) Mkdir(ctx context.Context, userKey, filename string) error {
	filename, err := cleanPath(filename, false)
	if err != nil {
		return err
	}
	f, err := s.openFiles(ctx, userKey)
	if err != nil {
		return err
	}
	defer f.close()
	err = fileError(f.share.Mkdir(f.ctx, path.Join("files", filename), 0770))
	if cache, ok := s.backend.(interface{ InvalidateUsage(string) }); ok {
		cache.InvalidateUsage(userKey)
	}
	return err
}

func (s *Service) Remove(ctx context.Context, userKey, filename string) error {
	filename, err := cleanPath(filename, false)
	if err != nil {
		return err
	}
	f, err := s.openFiles(ctx, userKey)
	if err != nil {
		return err
	}
	defer f.close()
	// SMB Remove rejects nonempty directories. No recursive removal is exposed.
	err = fileError(f.share.Remove(f.ctx, path.Join("files", filename)))
	if cache, ok := s.backend.(interface{ InvalidateUsage(string) }); ok {
		cache.InvalidateUsage(userKey)
	}
	return err
}
