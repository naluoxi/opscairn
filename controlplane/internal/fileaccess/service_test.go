package fileaccess

import (
	"context"
	"errors"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pkg/sftp"
)

func localSession(t *testing.T) (*Session, string, context.CancelFunc) {
	t.Helper()
	root := t.TempDir()
	left, right := net.Pipe()
	server, err := sftp.NewServer(right, sftp.WithServerWorkingDirectory(root), sftp.WindowsRootEnumeratesDrives())
	if err != nil {
		t.Fatal(err)
	}
	go server.Serve()
	client, err := sftp.NewClientPipe(left, left)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	context.AfterFunc(ctx, func() { left.Close() })
	session := &Session{Client: client, close: left, ctx: ctx}
	t.Cleanup(func() { cancel(); session.Close(); server.Close() })
	return session, root, cancel
}

func TestFilesWindowsDriveRoot(t *testing.T) {
	if runtime.GOOS != "windows" {
		t.Skip("requires a Windows SFTP server")
	}
	session, root, _ := localSession(t)
	listing, err := session.List("/")
	if err != nil {
		t.Fatal(err)
	}
	drive := filepath.VolumeName(root)
	for _, entry := range listing.Entries {
		if entry.Directory && strings.EqualFold(entry.Name, drive) && listing.Path == "/" {
			return
		}
	}
	t.Fatalf("virtual root did not contain %q: %+v", drive, listing)
}

func TestFilesNativeIO(t *testing.T) {
	session, root, _ := localSession(t)
	if err := os.Mkdir(filepath.Join(root, "子目录"), 0700); err != nil {
		t.Fatal(err)
	}
	listing, err := session.List("")
	if err != nil || listing.Path != filepath.ToSlash(root) || len(listing.Entries) != 1 || !listing.Entries[0].Directory {
		t.Fatalf("initial HOME listing: %+v %v", listing, err)
	}
	filename := filepath.ToSlash(filepath.Join(root, "文件.txt"))
	if n, err := session.Upload(filename, strings.NewReader("first"), 5, false); err != nil || n != 5 {
		t.Fatal(n, err)
	}
	if _, err := session.Upload(filename, strings.NewReader("second"), 6, false); !errors.Is(err, ErrExists) {
		t.Fatal("overwrite without confirmation", err)
	}
	if _, err := session.Upload(filename, strings.NewReader("short"), 50, true); err == nil {
		t.Fatal("short transfer accepted")
	}
	original, _ := os.ReadFile(filename)
	if string(original) != "first" {
		t.Fatal("interrupted overwrite changed original")
	}
	if _, err := session.Upload(filename, strings.NewReader("second"), 6, true); err != nil {
		t.Fatal(err)
	}
	file, info, err := session.Download(filename)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	buf := make([]byte, 6)
	if _, err := file.Read(buf); err != nil || string(buf) != "second" || info.Size() != 6 {
		t.Fatal("download mismatch", err)
	}
	if _, _, err := session.Download(filepath.ToSlash(root)); !errors.Is(err, ErrInvalid) {
		t.Fatal("directory download accepted", err)
	}
	if _, err := session.Upload(filename, strings.NewReader(""), MaxSize+1, true); !errors.Is(err, ErrInvalid) {
		t.Fatal("size cap bypassed", err)
	}
	listing, err = session.List(root)
	if err != nil || len(listing.Entries) != 2 || !listing.Entries[0].Directory {
		t.Fatal("temporary file leaked or sorting failed", err)
	}
}

func TestFilesSymlinksFailuresAndCancellation(t *testing.T) {
	session, root, cancel := localSession(t)
	filename := filepath.ToSlash(filepath.Join(root, "target"))
	os.WriteFile(filename, []byte("original"), 0600)
	link := filepath.ToSlash(filepath.Join(root, "link"))
	if err := os.Symlink(filename, link); err != nil {
		t.Fatal(err)
	}
	if _, err := session.Upload(link, strings.NewReader("modified"), 8, true); !errors.Is(err, ErrInvalid) {
		t.Fatal("symbolic link overwrite allowed", err)
	}
	if _, err := session.Upload(filepath.ToSlash(filepath.Join(root, "partial")), strings.NewReader("x"), 5, false); err == nil {
		t.Fatal("short new file accepted")
	}
	if _, err := os.Stat(filepath.Join(root, "partial")); !os.IsNotExist(err) {
		t.Fatal("incomplete new file not removed")
	}
	if _, err := session.List("x\x00y"); !errors.Is(err, ErrInvalid) {
		t.Fatal("NUL accepted")
	}
	cancel()
	if _, err := session.List(root); err == nil {
		t.Fatal("cancelled connection kept working")
	}
}

func TestMkdirNamesAndNoClobber(t *testing.T) {
	session, root, _ := localSession(t)
	for _, name := range []string{"", ".", "..", "../escape", "a/b", "a\\b", "a\x00b", "a\nb", strings.Repeat("x", 256)} {
		if ValidName(name) {
			t.Fatalf("invalid child name accepted: %q", name)
		}
	}
	destination := filepath.Join(root, "新建目录")
	if err := session.Mkdir(destination); err != nil {
		t.Fatal(err)
	}
	if err := session.Mkdir(destination); !errors.Is(err, ErrNameExists) {
		t.Fatal("existing directory not rejected", err)
	}
	file := filepath.Join(root, "existing.txt")
	if err := os.WriteFile(file, []byte("original"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := session.Mkdir(file); !errors.Is(err, ErrNameExists) {
		t.Fatal("existing file not rejected", err)
	}
	content, _ := os.ReadFile(file)
	if string(content) != "original" {
		t.Fatal("mkdir clobbered file")
	}
}

func TestLargeDownloadsDoNotExpandCopyLimit(t *testing.T) {
	session, root, _ := localSession(t)
	filename := filepath.Join(root, "large-download.bin")
	file, err := os.Create(filename)
	if err != nil {
		t.Fatal(err)
	}
	if err := file.Truncate(MaxSize + 1); err != nil {
		file.Close()
		t.Fatal(err)
	}
	file.Close()
	body, info, err := session.Download(filename)
	if err != nil {
		t.Fatal("large download was refused", err)
	}
	defer body.Close()
	if info.Size() != MaxSize+1 {
		t.Fatal("incorrect length", info.Size())
	}
	var first [32]byte
	if n, err := body.Read(first[:]); err != nil || n != len(first) {
		t.Fatal("large download did not stream", n, err)
	}
	if _, _, err := session.CopySource(filename); !errors.Is(err, ErrInvalid) {
		t.Fatal("copy size limit was expanded", err)
	}
}

type irregularSFTPInfo struct{ os.FileInfo }

func (irregularSFTPInfo) Mode() os.FileMode { return 0666 }
func (irregularSFTPInfo) Sys() any          { return &sftp.FileStat{Mode: 0666} }

func TestSFTPMissingTypeIsNotARegularFile(t *testing.T) {
	info := irregularSFTPInfo{}
	if IsRegular(info) || fileMode(info)&os.ModeIrregular == 0 {
		t.Fatal("unrepresented SFTP type became regular (Windows junction)")
	}
}
