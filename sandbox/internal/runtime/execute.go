package runtime

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"io"
	"path"
	"strings"
	"time"

	osb "github.com/alibaba/OpenSandbox/sdks/sandbox/go"
	"github.com/naluoxi/opscairn/proto/workspace"
)

//go:embed files.py
var fileProgram string

func validateRequest(r workspace.Request) bool {
	if strings.ContainsAny(r.Path, "\x00\\") || len(r.Path) > 1024 || len(r.Command) > 64<<10 ||
		!r.ValidTransfer() || len(r.Content) > workspace.MaxFileBytes || len(r.NewText)+len(r.OldText) > workspace.MaxFileBytes ||
		r.StartLine < 0 || r.EndLine < 0 || (r.EndLine > 0 && r.StartLine > r.EndLine) {
		return false
	}
	for _, part := range strings.Split(r.Path, "/") {
		if part == ".." {
			return false
		}
	}
	if path.IsAbs(r.Path) && !strings.HasPrefix(r.Path, "/workspace/") && r.Path != "/workspace" {
		return false
	}
	switch r.Tool {
	case "pin", "unpin", "release", "remove", "remove_pinned":
		return validID.MatchString(r.Instance) && validID.MatchString(r.Revision)
	case "browse":
		return validID.MatchString(r.Instance) && len(r.After) <= 255
	case "delete", "workspace_list":
		return true
	case "workspace_search":
		return r.Query != "" && len(r.Query) <= 4096
	case "workspace_execute_shell":
		return strings.TrimSpace(r.Command) != "" && !strings.ContainsRune(r.Command, 0)
	case "workspace_edit_file":
		if r.OldText == "" {
			return false
		}
	case "workspace_import", "workspace_export", "workspace_read_file", "workspace_write_file":
	default:
		return false
	}
	return r.Path != "" && r.Path != "." && r.Path != "/workspace" && !strings.HasSuffix(r.Path, "/")
}

func command(ctx context.Context, argv ...string) osb.RunCommandRequest {
	uid := int32(1000)
	timeout := time.Minute
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
	}
	return osb.RunCommandRequest{Argv: argv, Cwd: "/workspace", UID: &uid, GID: &uid,
		Envs:    map[string]string{"HOME": "/workspace", "TMPDIR": "/workspace/.tmp"},
		Timeout: max(int64(1), timeout.Milliseconds())}
}

// Interrupt uses the execution ID from the init event, never a workspace or
// session identifier. A lost response does not imply that a mutation failed.
func (b *box) interrupt(id string) bool {
	if id == "" {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = b.execd.InterruptCommand(ctx, id)
	for ctx.Err() == nil {
		status, err := b.execd.GetCommandStatus(ctx, id)
		if err == nil && !status.Running {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-time.After(100 * time.Millisecond):
		}
	}
	return false
}

func (b *box) runBlock(ctx context.Context, r workspace.Request, emit func(workspace.Output), block *transferBlock) (workspace.Result, error) {
	shell := r.Tool == "workspace_execute_shell"
	args := []string{"/bin/bash", "--noprofile", "--norc", "-c", r.Command}
	if !shell {
		// Never give execd a user-selected path as root. Stage a request at
		// an unpredictable root-owned path outside the writable volume.
		stage := "/run/opscairn-" + randomID()
		r.WorkspaceID = ""
		if r.Path == "/workspace" {
			r.Path = "."
		}
		r.Path = path.Clean(strings.TrimPrefix(r.Path, "/workspace/"))
		payload, err := json.Marshal(struct {
			workspace.Request
			*transferBlock
		}{r, block})
		if err != nil {
			return failure("invalid_request", "Invalid file request"), nil
		}
		defer func() {
			clean, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = b.DeleteFiles(clean, []string{stage})
		}()
		var source io.Reader = bytes.NewReader(payload)
		if block != nil && r.Import != nil {
			source = io.MultiReader(source, strings.NewReader("\n"), bytes.NewReader(block.data))
		}
		err = b.UploadFile(ctx, source, osb.UploadFileOptions{
			// execd interprets decimal digits as an octal mode.
			FileName: path.Base(stage), Metadata: osb.FileMetadata{Path: stage, Mode: 444},
		})
		if err != nil {
			return failure("storage_unavailable", "Cannot stage Workspace file operation"), nil
		}
		args = []string{"/usr/bin/python3", "-I", "-S", "-c", fileProgram, stage}
	}
	var output bytes.Buffer
	total := 0
	limit := errors.New("output limit")
	handle := func(stream string) func(osb.OutputMessage) error {
		return func(msg osb.OutputMessage) error {
			total += len(msg.Text) + 1
			if total > 4<<20 {
				return limit
			}
			if shell {
				text := msg.Text
				if !strings.HasSuffix(text, "\n") {
					text += "\n"
				}
				if emit != nil {
					emit(workspace.Output{Stream: stream, Text: text})
				}
			} else if stream == "stdout" {
				// JSON is emitted in bounded ASCII lines. execd versions
				// differ on whether line endings are included in events.
				output.WriteString(strings.ReplaceAll(msg.Text, "\n", ""))
			}
			return nil
		}
	}
	result, err := b.RunCommandWithOpts(ctx, command(ctx, args...), &osb.ExecutionHandlers{
		SkipAccumulation: true, OnStdout: handle("stdout"), OnStderr: handle("stderr"),
	})
	if err != nil || result == nil || result.ExitCode == nil {
		if result != nil && b.interrupt(result.ID) {
			if ctx.Err() != nil {
				return workspace.Result{}, ctx.Err()
			}
			if errors.Is(err, limit) {
				return failure("output_limit", "Workspace output limit exceeded"), nil
			}
		}
		return failure("outcome_unknown", "Workspace execution outcome unknown. Check the files before retrying"), nil
	}
	if result.Error != nil && result.Error.Name == "CommandTimeout" {
		return workspace.Result{}, context.DeadlineExceeded
	}
	if shell {
		return workspace.Result{ExitCode: *result.ExitCode}, nil
	}
	var response struct {
		Error   string          `json:"error"`
		Version string          `json:"version"`
		Size    int64           `json:"size"`
		Value   json.RawMessage `json:"value"`
		Data    []byte          `json:"data"`
	}
	if *result.ExitCode != 0 || json.Unmarshal(output.Bytes(), &response) != nil || len(response.Data) > workspace.MaxFileBytes {
		return failure("outcome_unknown", "Could not verify the Workspace file operation"), nil
	}
	if response.Error != "" {
		if response.Error == "file_too_large" && block != nil {
			return failure("file_too_large", "Workspace file exceeds the configured transfer limit"), nil
		}
		messages := map[string]string{
			"file_changed":   "File changed during transfer",
			"invalid_path":   "Use a path within /workspace",
			"unsafe_file":    "Links and special files are not supported",
			"not_found":      "Workspace file not found",
			"not_text":       "Expected a UTF-8 text file",
			"edit_conflict":  "Old text must match exactly once",
			"file_too_large": "Workspace file exceeds 2 MiB",
			"disk_limit":     "Workspace disk quota reached",
		}
		if message := messages[response.Error]; message != "" {
			return failure(response.Error, message), nil
		}
		return failure("file_access", "Workspace file access denied"), nil
	}
	if block != nil {
		block.Version = response.Version
		if r.Export != nil {
			block.size = response.Size
			block.data = response.Data
		}
	}
	return workspace.Result{Value: response.Value}, nil
}
