package fileaccess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSFTPCopyPublishesOnlyCompleteNewFile(t *testing.T) {
	session, root, cancel := localSession(t)
	defer cancel()
	file := filepath.Join(root, "copy.txt")
	if _, err := session.CopyInto(session.ctx, file, strings.NewReader("partial"), 16); err == nil {
		t.Fatal("short transfer succeeded")
	}
	if items, err := os.ReadDir(root); err != nil || len(items) != 0 {
		t.Fatalf("short transfer left files: %v (%v)", items, err)
	}
	if n, err := session.CopyInto(session.ctx, file, strings.NewReader("complete"), 8); n != 8 || err != nil {
		t.Fatalf("copy returned %d, %v", n, err)
	}
	if _, err := session.CopyInto(session.ctx, file, strings.NewReader("other"), 5); !errors.Is(err, ErrNameExists) {
		t.Fatalf("existing target: %v", err)
	}
	if data, err := os.ReadFile(file); err != nil || string(data) != "complete" {
		t.Fatalf("destination bytes %q (%v)", data, err)
	}
	if items, err := os.ReadDir(root); err != nil || len(items) != 1 {
		t.Fatalf("successful transfer left staging files: %v (%v)", items, err)
	}
}

func TestPersonalCopyRejectsLinkedDirectory(t *testing.T) {
	session, root, cancel := localSession(t)
	defer cancel()
	actual := filepath.Join(root, "reports")
	if err := os.Mkdir(actual, 0700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(actual, link); err != nil {
		t.Fatal(err)
	}
	if err := session.CheckCopyDirectory(actual); err != nil {
		t.Fatal(err)
	}
	if err := session.CheckCopyDirectory(link); !errors.Is(err, ErrInvalid) {
		t.Fatal("linked directory accepted", err)
	}
	if err := session.CheckCopyDirectory(link + "/../reports"); !errors.Is(err, ErrInvalid) {
		t.Fatal("noncanonical path accepted", err)
	}
}
