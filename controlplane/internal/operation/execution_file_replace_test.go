package operation

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

func fileEditString(value string) *string { return &value }
func fileEditBool(value bool) *bool       { return &value }

func TestPartialFileEditExactReplacement(t *testing.T) {
	for _, test := range []struct {
		name, before, oldString, newString, after, code string
		all                                             bool
		count                                           int
	}{
		{name: "unique", before: "key=old\nuntouched\n", oldString: "old", newString: "new", after: "key=new\nuntouched\n", count: 1},
		{name: "all", before: "old old", oldString: "old", newString: "new", all: true, after: "new new", count: 2},
		{name: "non-overlapping", before: "aaa", oldString: "aa", newString: "b", all: true, after: "ba", count: 1},
		{name: "deletion", before: "left=remove\nright", oldString: "remove", newString: "", after: "left=\nright", count: 1},
		{name: "unchanged", before: "old", oldString: "old", newString: "old", after: "old", count: 1},
		{name: "unicode", before: "原文\t配置=旧值", oldString: "旧值", newString: "新值", after: "原文\t配置=新值", count: 1},
		{name: "BOM-and-CRLF", before: "\ufeffkey=old\r\nlast", oldString: "old\r\n", newString: "new\r\n", after: "\ufeffkey=new\r\nlast", count: 1},
		{name: "mixed-unrelated", before: "one\r\nkey=old\nlast\r\n", oldString: "old", newString: "new", after: "one\r\nkey=new\nlast\r\n", count: 1},
		{name: "mixed-local-exact", before: "a\r\nb\nc", oldString: "a\r\nb\n", newString: "x\r\ny\n", after: "x\r\ny\nc", count: 1},
		{name: "mixed-local-add-line", before: "a\r\nb\nc", oldString: "a\r\nb\n", newString: "x\r\ny\nz\n", after: "x\r\ny\nz\nc", count: 1},
		{name: "mixed-local-delete-line", before: "a\r\nb\nc", oldString: "a\r\nb\n", newString: "x\n", after: "x\nc", count: 1},
		{name: "mixed-local-no-newline", before: "a\r\nb\nc", oldString: "a\r\nb\n", newString: "x", after: "xc", count: 1},
		{name: "mixed-local-normalized-LF", before: "a\r\nb\n", oldString: "a\r\nb\n", newString: "x\ny\n", code: "file_line_ending_mismatch"},
		{name: "mixed-local-normalized-CRLF", before: "a\r\nb\n", oldString: "a\r\nb\n", newString: "x\r\ny\r\n", code: "file_line_ending_mismatch"},
		{name: "mixed-local-reordered", before: "a\r\nb\n", oldString: "a\r\nb\n", newString: "x\ny\r\n", code: "file_line_ending_mismatch"},
		{name: "mixed-local-more-normalized-lines", before: "a\r\nb\n", oldString: "a\r\nb\n", newString: "x\ny\nz\n", code: "file_line_ending_mismatch"},
		{name: "empty-old", before: "text", code: "invalid_execution_arguments"},
		{name: "not-found", before: "old", oldString: "Old", newString: "new", code: "file_match_not_found"},
		{name: "ambiguous", before: "old old", oldString: "old", newString: "new", code: "file_match_ambiguous"},
		{name: "no-whitespace-normalization", before: "a\tb", oldString: "a b", code: "file_match_not_found"},
		{name: "CRLF-not-LF", before: "old\r\n", oldString: "old\n", newString: "new\n", code: "file_match_not_found"},
		{name: "CRLF-replacement", before: "old\r\n", oldString: "old\r\n", newString: "new\n", code: "file_line_ending_mismatch"},
		{name: "LF-replacement", before: "old\n", oldString: "old\n", newString: "new\r\n", code: "file_line_ending_mismatch"},
		{name: "insertion-uses-local-ending", before: "old\r\n", oldString: "old", newString: "one\ntwo", code: "file_line_ending_mismatch"},
		{name: "last-line-uses-nearby-ending", before: "first\r\nold", oldString: "old", newString: "one\ntwo", code: "file_line_ending_mismatch"},
		{name: "all-matches-must-agree", before: "old\nold\r\n", oldString: "old", newString: "one\ntwo", all: true, code: "file_line_ending_mismatch"},
		{name: "no-existing-ending", before: "old", oldString: "old", newString: "one\r\ntwo", after: "one\r\ntwo", count: 1},
		{name: "BOM-removal", before: "\ufeffold", oldString: "\ufeffold", newString: "new", code: "file_encoding_changed"},
		{name: "BOM-addition", before: "old", oldString: "old", newString: "\ufeffnew", code: "file_encoding_changed"},
		{name: "invalid-original-UTF8", before: "\xffold", oldString: "old", newString: "new", code: "invalid_execution_arguments"},
		{name: "invalid-old-UTF8", before: "old", oldString: "\xff", newString: "new", code: "invalid_execution_arguments"},
		{name: "invalid-new-UTF8", before: "old", oldString: "old", newString: "\xff", code: "invalid_execution_arguments"},
		{name: "NUL", before: "old", oldString: "old", newString: "\x00", code: "invalid_execution_arguments"},
		{name: "output-limit", before: "oo", oldString: "o", newString: strings.Repeat("x", execution.MaxFileBytes), all: true, code: "file_size_limit"},
		{name: "input-limit", before: strings.Repeat("x", execution.MaxFileBytes+1), oldString: "x", newString: "y", all: true, code: "file_size_limit"},
	} {
		t.Run(test.name, func(t *testing.T) {
			after, count, err := replaceFileText(test.before, test.oldString, test.newString, test.all)
			if test.code != "" {
				if ExecutionErrorCode(err) != test.code || after != "" || count != 0 {
					t.Fatalf("failed replacement produced content or wrong error: %q %d %v", after, count, err)
				}
				return
			}
			if err != nil || after != test.after || count != test.count {
				t.Fatalf("replacement changed exact bytes/count: after=%q count=%d err=%v", after, count, err)
			}
		})
	}
}

func partialEditReceipt() (sealedExecution, execution.FileSnapshot) {
	before := execution.FileSnapshot{Path: "/etc/example.conf", ParentPath: "/etc", ParentIdentity: "directory", Identity: "old-inode", Exists: true,
		Content: "old\n", Size: 4, Hash: fmt.Sprintf("%x", sha256.Sum256([]byte("old\n"))), Mode: 0644, UID: 0, GID: 0}
	after := "new\n"
	sealed := sealedExecution{Action: "edit_file", Request: ExecutionRequest{SnapshotID: 40, OldString: fileEditString("old"), NewString: fileEditString("new")},
		HostManagement: &hostManagementPlan{File: &before, After: &after, Replacements: 1}}
	actual := before
	actual.Content, actual.Identity = after, "new-inode"
	actual.Hash = fmt.Sprintf("%x", sha256.Sum256([]byte(after)))
	return sealed, actual
}

func TestPartialFileEditDiffUsesSealedAfterAndCount(t *testing.T) {
	sealed, _ := partialEditReceipt()
	sealed.Request.Content = "untrusted replacement of the sealed after"
	diff := executionFileDiff(sealed)
	if diff == nil || diff.After != "new\n" || diff.Before != "old\n" || diff.Replacements != 1 || diff.ReplaceAll == nil || *diff.ReplaceAll {
		t.Fatalf("diff lost its sealed replacement contract: %+v", diff)
	}
	sealed.HostManagement.After = nil
	diff = executionFileDiff(sealed)
	if diff.After != sealed.Request.Content || diff.ReplaceAll != nil || diff.Replacements != 0 {
		t.Fatalf("V6 diff changed shape or semantics: %+v", diff)
	}
}

func TestPartialFileEditNewBaselineRequiresConfirmedActualSnapshot(t *testing.T) {
	for _, change := range []string{"none", "unknown", "error", "wrong-id", "missing", "content", "hash", "size", "path", "parent", "parent-identity", "identity", "mode", "owner", "missing-file", "status"} {
		t.Run(change, func(t *testing.T) {
			sealed, actual := partialEditReceipt()
			result := &execution.ManagementResponse{ID: "41", Status: "completed", OutcomeKnown: true, File: &actual}
			switch change {
			case "unknown":
				result.OutcomeKnown = false
			case "error":
				result.ErrorCode = "file_snapshot_changed"
			case "wrong-id":
				result.ID = "42"
			case "missing":
				result.File = nil
			case "content":
				actual.Content = "different\n"
			case "hash":
				actual.Hash = strings.Repeat("0", 64)
			case "size":
				actual.Size++
			case "path":
				actual.Path = "/etc/another.conf"
			case "parent":
				actual.ParentPath = "/another"
			case "parent-identity":
				actual.ParentIdentity = "another-parent"
			case "identity":
				actual.Identity = ""
			case "mode":
				actual.Mode = 0777
			case "owner":
				actual.UID++
			case "missing-file":
				actual.Exists = false
			case "status":
				result.Status = "running"
			}
			data, err := (&ExecutionService{}).managementResult(sealed, 41, result, nil)
			if change != "none" {
				if err == nil || data["snapshot_id"] != nil || data["file_snapshot"] != nil {
					t.Fatalf("unconfirmed result created a baseline: data=%+v err=%v", data, err)
				}
				if change != "error" && !errors.Is(err, ErrOutcomeUnknown) {
					t.Fatalf("unconfirmed snapshot lost unknown outcome: %v", err)
				}
				return
			}
			if err != nil || data["snapshot_id"] != idgen.ID(41) || data["previous_snapshot_id"] != idgen.ID(40) || data["replacements"] != 1 || data["file_snapshot"] != &actual {
				t.Fatalf("confirmed edit did not supply its actual new baseline: data=%+v err=%v", data, err)
			}
			encoded, _ := json.Marshal(data)
			public := currentResultVersion.project(encoded, false)
			if strings.Contains(string(public), "file_snapshot") || strings.Contains(string(public), "new-inode") || !strings.Contains(string(public), "snapshot_id") || !strings.Contains(string(public), "replacements") {
				t.Fatalf("public result leaked identity or removed the usable baseline/count: %s", public)
			}
		})
	}
}

func TestPartialFileEditNoChangeIsNotReportedAsModification(t *testing.T) {
	sealed, _ := partialEditReceipt()
	actual := *sealed.HostManagement.File
	sealed.HostManagement.After = &actual.Content
	sealed.Request.NewString = sealed.Request.OldString
	data, err := (&ExecutionService{}).managementResult(sealed, 41, &execution.ManagementResponse{ID: "41", Status: "completed", OutcomeKnown: true, File: &actual}, nil)
	if err != nil || data["changed"] != false || data["snapshot_id"] != idgen.ID(41) {
		t.Fatalf("unchanged content became a modification or lost its confirmed baseline: %+v %v", data, err)
	}
}
