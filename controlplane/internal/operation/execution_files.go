package operation

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

type ExecutionFileDiff struct {
	Path         string `json:"path"`
	Before       string `json:"before"`
	After        string `json:"after"`
	ReplaceAll   *bool  `json:"replace_all,omitempty"`
	Replacements int    `json:"replacements,omitempty"`
}

func executionFileDiff(sealed sealedExecution) *ExecutionFileDiff {
	if sealed.Action != "edit_file" || sealed.HostManagement == nil || sealed.HostManagement.File == nil {
		return nil
	}
	diff := &ExecutionFileDiff{Path: sealed.HostManagement.File.Path, Before: sealed.HostManagement.File.Content, After: sealed.Request.Content}
	if sealed.HostManagement.After != nil {
		diff.After = *sealed.HostManagement.After
		replaceAll := sealed.Request.ReplaceAll != nil && *sealed.Request.ReplaceAll
		diff.ReplaceAll = &replaceAll
		diff.Replacements = sealed.HostManagement.Replacements
	}
	return diff
}

func (s *ExecutionService) prepareHostManagement(ctx context.Context, actor *auth.User, token string, conversation idgen.ID, item *managedExecution, action string, request *ExecutionRequest, toolVersion int, mode Mode) (*hostManagementPlan, Risk, error) {
	plan := &hostManagementPlan{}
	partial := request.OldString != nil || request.NewString != nil || request.ReplaceAll != nil
	if toolVersion < 6 || (toolVersion > 9 && !SupportsPersonalCopy(toolVersion)) || toolVersion == 6 && partial {
		return nil, Risk{}, executionFailure("invalid_execution_arguments", "执行参数与当前工具版本不一致")
	}
	if action == "read_file" {
		if !path.IsAbs(request.Path) || len(request.Path) > execution.MaxFilePathBytes || strings.ContainsRune(request.Path, 0) || request.SnapshotID != 0 || request.Content != "" || partial {
			return nil, Risk{}, executionFailure("invalid_execution_arguments", "需要绝对文件路径")
		}
		request.Path = path.Clean(request.Path)
		return plan, Risk{}, nil
	}
	if action != "edit_file" {
		return nil, Risk{}, executionFailure("invalid_execution_arguments", "执行参数无效")
	}
	if toolVersion >= 7 && (request.Content != "" || request.OldString == nil || request.NewString == nil) {
		return nil, Risk{}, executionFailure("invalid_execution_arguments", "局部编辑需要 old_string 和 new_string，不接受 content")
	}
	if len(request.Content) > execution.MaxFileBytes || !utf8.ValidString(request.Content) || strings.ContainsRune(request.Content, 0) {
		return nil, Risk{}, executionFailure("invalid_execution_arguments", "需要提交有效的完整文件内容")
	}
	if request.SnapshotID <= 0 {
		return nil, Risk{}, executionFailure("file_snapshot_required", "缺少文件基线，请先调用 asset_read_file 并使用返回的 snapshot_id 提交修改")
	}
	source, data, err := s.managementSnapshot(ctx, actor, token, conversation, request.SnapshotID, item, toolVersion >= 7)
	if err != nil {
		return nil, Risk{}, executionFailure("file_snapshot_invalid", "文件基线已失效，请重新读取")
	}
	var snapshot execution.FileSnapshot
	if json.Unmarshal(data["file_snapshot"], &snapshot) != nil || !path.IsAbs(snapshot.Path) || len(snapshot.Path) > execution.MaxFilePathBytes || strings.ContainsRune(snapshot.Path, 0) || snapshot.Path != path.Clean(snapshot.Path) {
		return nil, Risk{}, executionFailure("file_snapshot_invalid", "文件基线已失效，请重新读取")
	}
	if source.Action == "edit_file" && !confirmedFileEditSnapshot(source, &snapshot) {
		return nil, Risk{}, executionFailure("file_snapshot_invalid", "文件基线已失效，请重新读取")
	}
	if request.Path != "" && (!path.IsAbs(request.Path) || len(request.Path) > execution.MaxFilePathBytes || strings.ContainsRune(request.Path, 0) || path.Clean(request.Path) != snapshot.Path) {
		return nil, Risk{}, executionFailure("file_snapshot_target_mismatch", "path 必须与 snapshot_id 对应的绝对文件路径一致；修改其他文件前请先读取该文件")
	}
	plan.File = &snapshot
	request.Path = snapshot.Path
	content := request.Content
	if toolVersion >= 7 {
		if !snapshot.Exists {
			return nil, Risk{}, executionFailure("file_not_found", "局部编辑仅支持已有文件，请先读取已存在的文件")
		}
		content, plan.Replacements, err = replaceFileText(snapshot.Content, *request.OldString, *request.NewString, request.ReplaceAll != nil && *request.ReplaceAll)
		if err != nil {
			return nil, Risk{}, err
		}
		plan.After = &content
	}
	if item.direct != nil {
		return plan, Risk{}, nil
	}
	return plan, fileEditRisk(mode, snapshot, content), nil
}

func executionHasFields(raw json.RawMessage, names ...string) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return false
	}
	for _, name := range names {
		if _, present := fields[name]; present {
			return true
		}
	}
	return false
}

func replaceFileText(before, oldString, newString string, replaceAll bool) (string, int, error) {
	for _, text := range []string{before, oldString, newString} {
		if !utf8.ValidString(text) || strings.ContainsRune(text, 0) {
			return "", 0, executionFailure("invalid_execution_arguments", "文件和替换片段必须为有效 UTF-8 文本")
		}
		if len(text) > execution.MaxFileBytes {
			return "", 0, executionFailure("file_size_limit", "文件或替换片段超过大小限制")
		}
	}
	if oldString == "" {
		return "", 0, executionFailure("invalid_execution_arguments", "old_string 不能为空")
	}
	count := strings.Count(before, oldString)
	if count == 0 {
		return "", 0, executionFailure("file_match_not_found", "old_string 未匹配，请重新读取文件并使用精确片段")
	}
	if count > 1 && !replaceAll {
		return "", 0, executionFailure("file_match_ambiguous", "old_string 匹配多处，请提供唯一片段或显式设置 replace_all")
	}
	if !replacementLineEndingsMatch(before, oldString, newString) {
		return "", 0, executionFailure("file_line_ending_mismatch", "new_string 的换行符必须与目标片段一致")
	}
	size := len(before) + count*(len(newString)-len(oldString))
	if size > execution.MaxFileBytes {
		return "", 0, executionFailure("file_size_limit", "修改后的文件超过大小限制")
	}
	after := strings.ReplaceAll(before, oldString, newString)
	if strings.HasPrefix(before, "\ufeff") != strings.HasPrefix(after, "\ufeff") {
		return "", 0, executionFailure("file_encoding_changed", "替换不得改变文件的 UTF-8 BOM")
	}
	return after, count, nil
}

func fileLineEndingStyle(text string) (string, bool) {
	style := ""
	for index := 0; index < len(text); index++ {
		if text[index] != '\n' {
			continue
		}
		current := "\n"
		if index > 0 && text[index-1] == '\r' {
			current = "\r\n"
		}
		if style != "" && style != current {
			return "", true
		}
		style = current
	}
	return style, false
}

func replacementLineEndingsMatch(before, oldString, newString string) bool {
	newStyle, newMixed := fileLineEndingStyle(newString)
	if newStyle == "" && !newMixed {
		return true
	}
	oldStyle, oldMixed := fileLineEndingStyle(oldString)
	if oldMixed {
		oldEndings, newEndings := fileLineEndings(oldString), fileLineEndings(newString)
		shorter, longer := oldEndings, newEndings
		if len(shorter) > len(longer) {
			shorter, longer = longer, shorter
		}
		matched := 0
		for _, ending := range longer {
			if matched < len(shorter) && ending == shorter[matched] {
				matched++
			}
		}
		return matched == len(shorter)
	}
	if oldStyle != "" {
		return !newMixed && oldStyle == newStyle
	}
	for offset := 0; offset < len(before); {
		match := strings.Index(before[offset:], oldString)
		if match < 0 {
			break
		}
		match += offset
		end := strings.IndexByte(before[match+len(oldString):], '\n')
		if end >= 0 {
			end += match + len(oldString)
		} else {
			end = strings.LastIndexByte(before[:match], '\n')
		}
		if end >= 0 {
			style := "\n"
			if end > 0 && before[end-1] == '\r' {
				style = "\r\n"
			}
			if newMixed || newStyle != style {
				return false
			}
		}
		offset = match + len(oldString)
	}
	return true
}

func fileLineEndings(text string) []bool {
	var endings []bool
	for index := 0; index < len(text); index++ {
		if text[index] == '\n' {
			endings = append(endings, index > 0 && text[index-1] == '\r')
		}
	}
	return endings
}

func confirmedFileEditSnapshot(sealed sealedExecution, snapshot *execution.FileSnapshot) bool {
	if snapshot == nil || sealed.HostManagement == nil || sealed.HostManagement.File == nil || sealed.HostManagement.After == nil {
		return false
	}
	before := sealed.HostManagement.File
	after := *sealed.HostManagement.After
	return snapshot.Exists && snapshot.Path == before.Path && snapshot.ParentPath == before.ParentPath &&
		snapshot.ParentIdentity == before.ParentIdentity && snapshot.Identity != "" && snapshot.Content == after &&
		snapshot.Size == int64(len(after)) && snapshot.Hash == fmt.Sprintf("%x", sha256.Sum256([]byte(after))) &&
		snapshot.Mode == before.Mode && snapshot.UID == before.UID && snapshot.GID == before.GID
}
