package fileaccess

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestTextReadsAreBoundedAndVersioned(t *testing.T) {
	session, root, _ := localSession(t)
	filename := filepath.Join(root, "config.txt")
	original := []byte("\xef\xbb\xbf名称=first\r\n")
	if err := os.WriteFile(filename, original, 0644); err != nil {
		t.Fatal(err)
	}
	first, err := session.ReadText(filename)
	if err != nil || first.Content != string(original) || first.Version == "" {
		t.Fatal("BOM/CRLF read changed", err)
	}
	if err := os.WriteFile(filename, []byte("\xef\xbb\xbf名称=other\r\n"), 0644); err != nil {
		t.Fatal(err)
	}
	second, err := session.ReadText(filename)
	if err != nil || first.Version == second.Version {
		t.Fatal("same-length modification retained version", err)
	}
	for _, data := range [][]byte{{0xff, 0xfe}, {'a', 0, 'b'}, make([]byte, MaxTextSize+1)} {
		if err := os.WriteFile(filename, data, 0644); err != nil {
			t.Fatal(err)
		}
		if _, err := session.ReadText(filename); !errors.Is(err, ErrText) {
			t.Fatal("invalid/oversized text accepted", err)
		}
	}
	link := filepath.Join(root, "link.txt")
	if err := os.Symlink(filename, link); err != nil {
		t.Fatal(err)
	}
	if _, err := session.ReadText(link); !errors.Is(err, ErrInvalid) {
		t.Fatal("leaf symlink accepted", err)
	}
}

func TestSFTPTextSaveAndPermissionBoundaries(t *testing.T) {
	session, root, _ := localSession(t)
	filename := filepath.Join(root, "editable.txt")
	original := "\xef\xbb\xbf名称=first\r\n"
	if err := os.WriteFile(filename, []byte(original), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filename, 0644); err != nil {
		t.Fatal(err)
	}
	first, err := session.ReadText(filename)
	if err != nil {
		t.Fatal(err)
	}
	originalInfo, err := os.Stat(filename)
	if err != nil {
		t.Fatal(err)
	}
	saved, err := session.SaveText(filename, first.Version, "\xef\xbb\xbf名称=second\r\n")
	if err != nil {
		t.Fatal(err)
	}
	if after, err := os.Stat(filename); err != nil || os.SameFile(originalInfo, after) {
		t.Fatal("SFTP save did not replace the original file", err)
	}
	if saved.Content != "\xef\xbb\xbf名称=second\r\n" {
		t.Fatal("BOM/CRLF changed")
	}
	if _, err := session.SaveText(filename, first.Version, "stale"); !errors.Is(err, ErrChanged) {
		t.Fatal("stale save accepted", err)
	}
	attrs, err := session.Attributes(filename)
	if err != nil {
		t.Fatal(err)
	}
	if attrs.RenameSupported {
		t.Fatal("SFTP claimed no-clobber rename")
	}
	if _, err := session.Rename(filename, "renamed", attrs.Version); !errors.Is(err, ErrUnsupported) {
		t.Fatal(err)
	}
	changed, err := session.Chmod(filename, attrs.Version, 0755)
	if err != nil || changed.Permissions != 0755 {
		t.Fatal("chmod/readback", err)
	}
	if _, err := session.Chmod(filename, changed.Version, 04755); !errors.Is(err, ErrInvalid) {
		t.Fatal("new special bit accepted", err)
	}
	directory := filepath.Join(root, "sticky")
	if err := os.Mkdir(directory, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(directory, os.ModeSticky|0755); err != nil {
		t.Fatal(err)
	}
	before, err := session.Attributes(directory)
	if err != nil {
		t.Fatal(err)
	}
	after, err := session.Chmod(directory, before.Version, 01700)
	if err != nil || after.Permissions != 01700 {
		t.Fatal("directory special bit lost", err)
	}
}

func TestSFTPChmodRetainsExistingSpecialBits(t *testing.T) {
	for _, entry := range []struct {
		name    string
		flag    os.FileMode
		special uint32
	}{
		{"suid", os.ModeSetuid, 04000},
		{"sgid", os.ModeSetgid, 02000},
		{"sticky", os.ModeSticky, 01000},
		{"combined", os.ModeSetuid | os.ModeSetgid | os.ModeSticky, 07000},
	} {
		t.Run(entry.name, func(t *testing.T) {
			session, root, _ := localSession(t)
			filename := filepath.Join(root, "permissions.txt")
			if err := os.WriteFile(filename, []byte("permission verification\n"), 0600); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(filename, entry.flag|0755); err != nil {
				t.Fatal(err)
			}
			before, err := session.Attributes(filename)
			if err != nil || before.Permissions != entry.special|0755 {
				t.Fatal("initial special bits missing", err)
			}
			after, err := session.Chmod(filename, before.Version, entry.special|0750)
			if err != nil || after.Permissions != entry.special|0750 {
				t.Fatal("special bits changed", err)
			}
			actual, err := os.Stat(filename)
			if err != nil || permissions(actual.Mode()) != entry.special|0750 {
				t.Fatal("filesystem readback mismatch", err)
			}
			if _, err := session.Chmod(filename, after.Version, 0750); !errors.Is(err, ErrInvalid) {
				t.Fatal("special bits removed", err)
			}
		})
	}
}
