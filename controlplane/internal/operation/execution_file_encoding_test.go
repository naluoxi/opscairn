package operation

import (
	"encoding/json"
	"testing"
	"unicode/utf8"
)

func TestV7FileEntryRejectsLossyJSONTextBeforeMatching(t *testing.T) {
	for _, test := range []struct {
		name string
		raw  string
	}{
		{"invalid-raw-UTF8", "{\"old_string\":\"\xff\",\"new_string\":\"new\"}"},
		{"unpaired-high", `{"old_string":"\ud800","new_string":"new"}`},
		{"unpaired-low", `{"old_string":"\udfff","new_string":"new"}`},
		{"high-before-text", `{"old_string":"\ud800suffix","new_string":"new"}`},
		{"high-before-BMP", `{"old_string":"\ud800\u0041","new_string":"new"}`},
		{"high-before-high", `{"old_string":"\ud800\ud801","new_string":"new"}`},
		{"unpaired-new", `{"old_string":"old","new_string":"\ud800"}`},
	} {
		t.Run(test.name, func(t *testing.T) {
			// This reproduces the lossy standard decoder path: the replacement
			// rune is valid UTF-8 and can match a genuine existing U+FFFD.
			legacy, err := decodeExecution(json.RawMessage(test.raw))
			if err != nil || legacy.OldString == nil || legacy.NewString == nil {
				t.Fatalf("fixture did not reach the standard decoder behavior: %v", err)
			}
			if !utf8.ValidString(*legacy.OldString) || !utf8.ValidString(*legacy.NewString) {
				t.Fatal("the decoder no longer produces valid replacement text")
			}
			if test.name == "unpaired-high" {
				after, count, err := replaceFileText("left\ufffdright", *legacy.OldString, *legacy.NewString, false)
				if err != nil || count != 1 || after != "leftnewright" {
					t.Fatal("fixture no longer reproduces unintended replacement-rune matching")
				}
			}
			for _, action := range []string{"read_file", "edit_file"} {
				request, err := decodeHostManagementRequest(json.RawMessage(test.raw), 7, action)
				if ExecutionErrorCode(err) != "invalid_execution_arguments" || request.OldString != nil || request.NewString != nil {
					t.Fatalf("lossy file encoding reached %s: request=%+v error=%v", action, request, err)
				}
			}
		})
	}
}

func TestV7FileEntryPreservesLegalUnicodeWithoutRepair(t *testing.T) {
	for _, test := range []struct {
		name, encoded, expected string
	}{
		{"explicit-replacement-rune", `"\ufffd"`, "\ufffd"},
		{"literal-replacement-rune", "\"\ufffd\"", "\ufffd"},
		{"paired-surrogates", `"\ud83d\ude00"`, "😀"},
		{"literal-Unicode", "\"配置😀\"", "配置😀"},
		{"escaped-surrogate-spelling", `"\\ud800"`, `\ud800`},
		{"escaped-backslash-and-quote", `"\\\""`, "\\\""},
		{"unchanged-CRLF", `"old\r\n"`, "old\r\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			raw := json.RawMessage(`{"old_string":` + test.encoded + `,"new_string":"new"}`)
			request, err := decodeHostManagementRequest(raw, 7, "edit_file")
			if err != nil || request.OldString == nil || request.NewString == nil || *request.OldString != test.expected {
				t.Fatalf("legal exact Unicode was rejected or rewritten: request=%+v error=%v", request, err)
			}
			after, count, err := replaceFileText("left"+test.expected+"right", *request.OldString, *request.NewString, false)
			if err != nil || count != 1 || after != "leftnewright" {
				t.Fatalf("legal Unicode cannot be matched exactly after entry validation: after=%q count=%d error=%v", after, count, err)
			}
		})
	}
}

func TestV7FileEntryValidatesReadPathWithoutChangingV6Content(t *testing.T) {
	request, err := decodeHostManagementRequest(json.RawMessage(`{"path":"/tmp/\ud800"}`), 7, "read_file")
	if ExecutionErrorCode(err) != "invalid_execution_arguments" || request.Path != "" {
		t.Fatalf("Read target was silently repaired: request=%+v error=%v", request, err)
	}
	request, err = decodeHostManagementRequest(json.RawMessage(`{"path":"/tmp/\ud83d\ude00"}`), 7, "read_file")
	if err != nil || request.Path != "/tmp/😀" {
		t.Fatalf("valid Unicode Read target changed: request=%+v error=%v", request, err)
	}
	request, err = decodeHostManagementRequest(json.RawMessage(`{"content":"existing \ufffd full content\r\n"}`), 6, "edit_file")
	if err != nil || request.Content != "existing \ufffd full content\r\n" {
		t.Fatalf("V6 complete-content decoding changed: request=%+v error=%v", request, err)
	}
}
