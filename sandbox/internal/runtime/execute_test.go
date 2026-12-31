package runtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/proto/workspace"
)

func TestValidateRequest(t *testing.T) {
	for _, req := range []workspace.Request{
		{Tool: "workspace_export", Path: "/etc/hosts"},
		{Tool: "workspace_read_file", Path: "/workspace/../run"},
		{Tool: "workspace_read_file", Path: "a/../b"},
		{Tool: "workspace_read_file", Path: "a", StartLine: 3, EndLine: 1},
		{Tool: "workspace_read_file", Path: "a\x00b"},
		{Tool: "workspace_edit_file", Path: "file"},
		{Tool: "workspace_import", Path: "file", Size: workspace.MaxTransferBytes + 1},
		{Tool: "execute_shell", Command: "true"},
	} {
		if validateRequest(req) {
			t.Errorf("invalid argument accepted: %s %s", req.Tool, req.Path)
		}
	}
}

func TestFileProgram(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("Python 3 is required")
	}
	root := t.TempDir()
	dir := filepath.Join(root, "volume")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	run := func(req workspace.Request, wantError string) workspace.Result {
		t.Helper()
		payload, _ := json.Marshal(struct {
			workspace.Request
			transferBlock
		}{req, transferBlock{Transfer: "test"}})
		if req.Import != nil {
			data, _ := req.Import(t.Context())
			payload = append(append(payload, '\n'), data...)
		}
		name := filepath.Join(root, "request")
		if err := os.WriteFile(name, payload, 0600); err != nil {
			t.Fatal(err)
		}
		cmd := exec.CommandContext(t.Context(), python, "-I", "-S", "-c", fileProgram, name)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		var reply struct {
			Error string
			Value json.RawMessage
			Data  []byte
		}
		if err != nil || json.Unmarshal(bytes.ReplaceAll(out, []byte("\n"), nil), &reply) != nil || reply.Error != wantError {
			t.Fatalf("%s: expected %q, got %q (%v)", req.Tool, wantError, reply.Error, err)
		}
		if req.Export != nil && reply.Error == "" {
			_ = req.Export(t.Context(), int64(len(reply.Data)), reply.Data)
		}
		return workspace.Result{Value: reply.Value}
	}
	for i := range 101 {
		if err := os.WriteFile(filepath.Join(dir, fmt.Sprintf("page%03d", i)), []byte("hello"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	var page struct {
		Entries []struct {
			Name string
			File bool
			Size int
		}
		After string
	}
	for _, count := range []int{100, 1} {
		result := run(workspace.Request{Tool: "browse", After: page.After}, "")
		if json.Unmarshal(result.Value, &page) != nil || len(page.Entries) != count || !page.Entries[0].File || page.Entries[0].Size != 5 {
			t.Fatal("bad directory page")
		}
	}
	if page.After != "" || page.Entries[0].Name != "page100" {
		t.Fatal("bad continuation")
	}
	name := "a/b.txt"
	run(workspace.Request{Tool: "workspace_write_file", Path: name, Content: "foo\nbar\nfoo\n"}, "")
	run(workspace.Request{Tool: "workspace_edit_file", Path: name, OldText: "foo", NewText: "wrong"}, "edit_conflict")
	run(workspace.Request{Tool: "workspace_edit_file", Path: name, OldText: "bar", NewText: "$literal"}, "")
	r := run(workspace.Request{Tool: "workspace_read_file", Path: name, StartLine: 2, EndLine: 2}, "")
	if !strings.Contains(string(r.Value), `"content":"$literal\n"`) {
		t.Fatal("line range or literal replacement")
	}
	for _, target := range []string{".", "a", name} {
		r = run(workspace.Request{Tool: "workspace_search", Path: target, Query: "$literal"}, "")
		if !strings.Contains(string(r.Value), `"path":"a/b.txt","line":2`) {
			t.Fatalf("literal match in %s", target)
		}
	}
	r = run(workspace.Request{Tool: "workspace_list", Path: "a"}, "")
	if !strings.Contains(string(r.Value), `"name":"b.txt"`) {
		t.Fatal("directory listing")
	}
	binary := bytes.Repeat([]byte{0, 255}, 10000)
	source := func(context.Context) ([]byte, error) { return binary, nil }
	run(workspace.Request{Tool: "workspace_import", Path: "bytes", Size: int64(len(binary)), Import: source}, "")
	var result []byte
	run(workspace.Request{Tool: "workspace_export", Path: "bytes", Limit: workspace.MaxTransferBytes, Export: func(_ context.Context, _ int64, b []byte) error { result = b; return nil }}, "")
	if !bytes.Equal(result, binary) {
		t.Fatal("binary round trip")
	}
	if err := os.Symlink(root, filepath.Join(dir, "link")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../request", filepath.Join(dir, "leaf")); err != nil {
		t.Fatal(err)
	}
	run(workspace.Request{Tool: "workspace_write_file", Path: "leaf", Content: "overwrite"}, "unsafe_file")
	run(workspace.Request{Tool: "workspace_export", Path: "link/request"}, "file_access")
	run(workspace.Request{Tool: "workspace_search", Path: "leaf", Query: "test"}, "file_access")
	run(workspace.Request{Tool: "workspace_search", Path: "link/request", Query: "test"}, "file_access")
	run(workspace.Request{Tool: "workspace_import", Path: "link/write", Size: int64(len(binary)), Import: source}, "file_access")
	if err := os.Link(filepath.Join(dir, "bytes"), filepath.Join(dir, "hard")); err != nil {
		t.Fatal(err)
	}
	run(workspace.Request{Tool: "workspace_export", Path: "hard"}, "unsafe_file")
	run(workspace.Request{Tool: "workspace_search", Path: "hard", Query: "test"}, "unsafe_file")
}
