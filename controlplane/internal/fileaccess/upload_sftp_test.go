package fileaccess

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSFTPStagedUploadPreservesSpecialMode(t *testing.T) {
	session, root, _ := localSession(t)
	filename := filepath.Join(root, "upload.txt")
	if err := os.WriteFile(filename, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(filename, os.ModeSetuid|os.ModeSetgid|os.ModeSticky|0755); err != nil {
		t.Fatal(err)
	}
	n, pending, err := session.StageUpload(filename, strings.NewReader("replacement"), 11, true)
	if err != nil || pending != nil || n != 11 {
		t.Fatal("ordinary complete-property upload", err)
	}
	actual, _ := os.Stat(filename)
	if permissions(actual.Mode()) != 07755 {
		t.Fatal("special bits changed")
	}
}

func TestStagedDecisionRechecksTargetAndTemporaryFile(t *testing.T) {
	for _, change := range []string{"properties", "target", "content", "cancel"} {
		t.Run(change, func(t *testing.T) {
			session, root, _ := localSession(t)
			target := filepath.Join(root, "target")
			temporary := filepath.Join(root, ".opscairn-upload-test")
			os.WriteFile(target, []byte("original"), 0600)
			os.WriteFile(temporary, []byte("uploaded"), 0600)
			original, _ := session.snapshot(target)
			staged, _ := session.snapshot(temporary)
			prepared := &StagedUpload{session: session, Path: target, temporary: temporary, original: original, staged: staged, size: 8}
			switch change {
			case "properties":
				os.Chmod(temporary, 0644)
				changed, err := prepared.Commit()
				if err != nil || !changed {
					t.Fatal("old property approval accepted", err)
				}
				if content, _ := os.ReadFile(target); string(content) != "original" {
					t.Fatal("target replaced before renewed approval")
				}
				if changed, err := prepared.Commit(); err != nil || changed {
					t.Fatal("fresh approval not applied", err)
				}
			case "target":
				os.WriteFile(target, []byte("external"), 0600)
				if _, err := prepared.Commit(); !errors.Is(err, ErrChanged) {
					t.Fatal("target conflict ignored", err)
				}
			case "content":
				os.WriteFile(temporary, []byte("modified"), 0600)
				if _, err := prepared.Commit(); !errors.Is(err, ErrChanged) {
					t.Fatal("temporary content conflict ignored", err)
				}
			case "cancel":
				if err := prepared.Cancel(); err != nil {
					t.Fatal(err)
				}
				if _, err := os.Stat(temporary); !os.IsNotExist(err) {
					t.Fatal("temporary not cleaned")
				}
				if content, _ := os.ReadFile(target); string(content) != "original" {
					t.Fatal("cancel replaced target")
				}
			}
		})
	}
}
