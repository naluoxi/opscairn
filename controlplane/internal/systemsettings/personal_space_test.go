package systemsettings

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestPersonalSpaceDefaultValidation(t *testing.T) {
	for _, input := range []string{`"268435456"`, `"10737418240"`, `"17592186044416"`} {
		value, modelID, err := normalizeValue(PersonalSpaceDefaultCapacityBytes, json.RawMessage(input))
		if err != nil || string(value) != input || modelID != 0 {
			t.Fatalf("valid capacity %s: value=%s model=%d err=%v", input, value, modelID, err)
		}
	}
	for _, input := range []string{
		`null`, `10737418240`, `true`, `[]`, `{}`, `""`, `"0"`, `"-1"`,
		`"268435455"`, `"17592186044417"`, `"+268435456"`, `"0268435456"`,
		`"268435456 "`, `"268435456.0"`, `"1e10"`, `"9223372036854775808"`, `"268435456" null`,
	} {
		if _, _, err := normalizeValue(PersonalSpaceDefaultCapacityBytes, json.RawMessage(input)); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid capacity %s accepted: %v", input, err)
		}
	}
}
