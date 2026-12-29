//go:build linux || darwin

package filemanager

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/naluoxi/opscairn/agent/internal/aifile"
	"github.com/naluoxi/opscairn/proto/execution"
	"github.com/naluoxi/opscairn/proto/filemanagement"
	"golang.org/x/sys/unix"
)

func TestSaveTextEditsOriginalInodeWithoutDirectoryWrites(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "file")
	if err := os.WriteFile(name, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	original, err := os.Stat(name)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0700)
	m := New()
	read := filemanagement.Request{Operation: "read_text", Path: name}
	current, err := m.Handle(t.Context(), read)
	if err != nil {
		t.Fatal(err)
	}
	for _, content := range []string{"x", "longer\ncontent\n", "", "", "last"} {
		save := filemanagement.Request{Operation: "save_text", Path: name, Version: current.Version, Content: content}
		saved, err := m.Handle(t.Context(), save)
		if err != nil || saved.Content != content || saved.Size != int64(len(content)) {
			t.Fatalf("save %q returned %+v, %v", content, saved, err)
		}
		if content == current.Content && saved.Version != current.Version {
			t.Fatal("no-op save changed version")
		}
		if info, err := os.Stat(name); err != nil || !os.SameFile(original, info) {
			t.Fatalf("original inode replaced: %v", err)
		}
		current, err = m.Handle(t.Context(), read)
		if err != nil || current.Version != saved.Version || current.Content != content {
			t.Fatalf("reopen returned %+v, %v", current, err)
		}
	}
}

func TestSaveTextRefusesLinksAndFIFO(t *testing.T) {
	dir := t.TempDir()
	name := filepath.Join(dir, "file")
	if err := os.WriteFile(name, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(name, filepath.Join(dir, "alias")); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(name, link); err != nil {
		t.Fatal(err)
	}
	pipe := filepath.Join(dir, "pipe")
	if err := unix.Mkfifo(pipe, 0600); err != nil {
		t.Fatal(err)
	}
	m := New()
	current, err := m.Handle(t.Context(), filemanagement.Request{Operation: "read_text", Path: name})
	if err != nil {
		t.Fatal(err)
	}
	for path, want := range map[string]error{name: errMetadata, link: errInvalid, pipe: errInvalid} {
		save := filemanagement.Request{Operation: "save_text", Path: path, Version: current.Version, Content: "changed"}
		if _, err := m.Handle(t.Context(), save); !errors.Is(err, want) {
			t.Fatalf("save %s returned %v, want %v", path, err, want)
		}
	}
	if data, err := os.ReadFile(name); err != nil || string(data) != "initial" {
		t.Fatalf("unexpected change to original: %q, %v", data, err)
	}
}

func TestSaveTextProtectsSetIDBits(t *testing.T) {
	name := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(name, []byte("initial"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New()
	read := filemanagement.Request{Operation: "read_text", Path: name}
	for _, mode := range []uint32{04700, 02700} {
		if err := unix.Chmod(name, mode); err != nil {
			t.Fatal(err)
		}
		current, err := m.Handle(t.Context(), read)
		if err != nil || current.Permissions != mode {
			t.Fatalf("could not set mode %04o: %+v, %v", mode, current, err)
		}
		save := filemanagement.Request{Operation: "save_text", Path: name, Version: current.Version, Content: "changed"}
		if _, err := m.Handle(t.Context(), save); !errors.Is(err, errMetadata) {
			t.Fatalf("save to mode %04o returned %v", mode, err)
		}
		if got, err := m.Handle(t.Context(), read); err != nil || got.Version != current.Version {
			t.Fatalf("protected file changed: %+v, %v", got, err)
		}
	}
}

func TestWorkspaceAndAICompeteForSameVersion(t *testing.T) {
	name := filepath.Join(t.TempDir(), "config")
	if err := os.WriteFile(name, []byte("before"), 0600); err != nil {
		t.Fatal(err)
	}
	m := New()
	snapshot, err := aifile.Read(name)
	if err != nil {
		t.Fatal(err)
	}
	entry, err := m.Handle(t.Context(), filemanagement.Request{Operation: "read_text", Path: name})
	if err != nil {
		t.Fatal(err)
	}
	start := make(chan struct{})
	aiResult := make(chan error, 1)
	go func() {
		<-start
		_, err := aifile.EditContext(t.Context(), execution.FileRequest{Path: name, Expected: snapshot, Content: "AI"})
		aiResult <- err
	}()
	close(start)
	_, workspaceErr := m.Handle(t.Context(), filemanagement.Request{Operation: "save_text", Path: name, Version: entry.Version, Content: "workspace"})
	aiErr := <-aiResult
	got, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	switch {
	case aiErr == nil && errors.Is(workspaceErr, errChanged) && string(got) == "AI":
	case workspaceErr == nil && aifile.ErrorCode(aiErr) == "file_snapshot_changed" && string(got) == "workspace":
	default:
		t.Fatalf("AI %v, workspace %v, contents %q", aiErr, workspaceErr, got)
	}
}
