package operation

import (
	"encoding/json"
	"strconv"
	"unicode/utf8"
)

func decodeHostManagementRequest(raw json.RawMessage, toolVersion int, action string) (ExecutionRequest, error) {
	if toolVersion >= 7 && (len(raw) > 64*1024 || !validFileJSONEncoding(raw)) {
		return ExecutionRequest{}, executionFailure("invalid_execution_arguments", "文件参数必须为有效 UTF-8，Unicode 代理项必须成对")
	}
	request, err := decodeExecution(raw)
	if err != nil {
		return request, err
	}
	if (toolVersion == 6 || action == "read_file") && executionHasFields(raw, "old_string", "new_string", "replace_all") || toolVersion >= 7 && action == "edit_file" && (executionHasFields(raw, "content") || executionHasFields(raw, "replace_all") && request.ReplaceAll == nil) {
		return ExecutionRequest{}, executionFailure("invalid_execution_arguments", "执行参数与当前工具版本不一致")
	}
	return request, nil
}

// encoding/json replaces malformed UTF-8 and unpaired UTF-16 escapes with
// U+FFFD. Reject those representations before decoding V7 file parameters;
// explicit U+FFFD and escaped literal backslashes remain ordinary exact text.
func validFileJSONEncoding(raw []byte) bool {
	if !utf8.Valid(raw) {
		return false
	}
	quoted := false
	for index := 0; index < len(raw); index++ {
		if raw[index] == '"' {
			quoted = !quoted
			continue
		}
		if !quoted || raw[index] != '\\' {
			continue
		}
		index++
		if index >= len(raw) {
			return false
		}
		if raw[index] != 'u' {
			continue
		}
		if index+4 >= len(raw) {
			return false
		}
		value, err := strconv.ParseUint(string(raw[index+1:index+5]), 16, 16)
		if err != nil {
			return false
		}
		index += 4
		if value >= 0xdc00 && value <= 0xdfff {
			return false
		}
		if value < 0xd800 || value > 0xdbff {
			continue
		}
		if index+6 >= len(raw) || raw[index+1] != '\\' || raw[index+2] != 'u' {
			return false
		}
		low, err := strconv.ParseUint(string(raw[index+3:index+7]), 16, 16)
		if err != nil || low < 0xdc00 || low > 0xdfff {
			return false
		}
		index += 6
	}
	return !quoted
}
