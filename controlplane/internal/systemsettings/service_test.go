package systemsettings

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestNormalizeSettingValue(t *testing.T) {
	for _, input := range []string{"null", " null ", `"1"`, `"9223372036854775807"`} {
		t.Run(input, func(t *testing.T) {
			value, _, err := normalizeValue(ApprovalReviewModelID, json.RawMessage(input))
			if err != nil || !json.Valid(value) {
				t.Fatalf("valid value rejected: %s: %v", input, err)
			}
		})
	}
	for _, input := range []string{"", "1", "true", "[]", "{}", `""`, `"0"`, `"-1"`, `"+1"`, `"01"`, `"9223372036854775808"`, `"1" null`} {
		t.Run("invalid-"+input, func(t *testing.T) {
			if _, _, err := normalizeValue(ApprovalReviewModelID, json.RawMessage(input)); !errors.Is(err, ErrInvalid) {
				t.Fatalf("invalid value accepted: %s: %v", input, err)
			}
		})
	}
	if _, _, err := normalizeValue("arbitrary.secret", json.RawMessage(`"1"`)); !errors.Is(err, ErrInvalid) {
		t.Fatal("unregistered key accepted", err)
	}
}
