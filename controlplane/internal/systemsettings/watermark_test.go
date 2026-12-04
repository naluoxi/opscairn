package systemsettings

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestWatermarkValidation(t *testing.T) {
	for _, config := range []WatermarkConfig{
		defaultWatermark(),
		{Enabled: true, Text: "OpsCairn <script>& 研发", GapX: 0, GapY: 500, Angle: -90},
		{Enabled: true, Text: strings.Repeat("界", 120), GapX: 500, GapY: 0, Angle: 90},
	} {
		value, err := json.Marshal(config)
		if err != nil {
			t.Fatal(err)
		}
		normalized, modelID, err := normalizeValue(Watermark, value)
		var actual WatermarkConfig
		if err != nil || modelID != 0 || json.Unmarshal(normalized, &actual) != nil || actual != config {
			t.Fatalf("watermark changed or rejected: %+v -> %s: %v", config, normalized, err)
		}
	}
	for _, input := range []string{
		`null`, `{}`, `[]`, `true`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120}`,
		`{"enabled":null,"text":"","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":null,"gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":null,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":null,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":null}`,
		`{"enabled":"true","text":"","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":42,"gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":1.5,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":"120","angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":1.5}`,
		`{"enabled":true,"text":"","gap_x":-1,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":501,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":-1,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":501,"angle":-22}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":-91}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":91}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":-22,"html":true}`,
		`{"enabled":true,"text":"","gap_x":160,"gap_y":120,"angle":-22} null`,
		`{"enabled":true,"text":"line\nbreak","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"line\rbreak","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"tab\tstop","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"\u0000","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"\u0085","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"\u2028","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"\u2029","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"` + strings.Repeat("界", 121) + `","gap_x":160,"gap_y":120,"angle":-22}`,
		`{"enabled":true,"text":"` + strings.Repeat("a", 513) + `","gap_x":160,"gap_y":120,"angle":-22}`,
		"{\"enabled\":true,\"text\":\"\xff\",\"gap_x\":160,\"gap_y\":120,\"angle\":-22}",
	} {
		if _, _, err := normalizeValue(Watermark, json.RawMessage(input)); !errors.Is(err, ErrInvalid) {
			t.Errorf("invalid watermark accepted: %q: %v", input, err)
		}
	}
}
