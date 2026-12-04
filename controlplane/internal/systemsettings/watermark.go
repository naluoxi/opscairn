package systemsettings

import (
	"bytes"
	"context"
	"encoding/json"
	"unicode"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

const Watermark = "ui.watermark"

type WatermarkConfig struct {
	Enabled bool   `json:"enabled"`
	Text    string `json:"text"`
	GapX    int    `json:"gap_x"`
	GapY    int    `json:"gap_y"`
	Angle   int    `json:"angle"`
}

func defaultWatermark() WatermarkConfig {
	return WatermarkConfig{GapX: 160, GapY: 120, Angle: -22}
}

// Watermark exposes only the registered watermark setting to enabled users.
func (s *Service) Watermark(ctx context.Context, actor *auth.User) (Setting, error) {
	if actor == nil || actor.ID <= 0 {
		return Setting{}, authz.ErrDenied
	}
	var enabled bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled)", actor.ID).Scan(&enabled); err != nil {
		return Setting{}, err
	}
	if !enabled {
		return Setting{}, authz.ErrDenied
	}
	setting, err := s.read(ctx, Watermark)
	if err != nil {
		return Setting{}, err
	}
	setting.Value, err = normalizeWatermark(setting.Value)
	if err != nil {
		return Setting{}, err
	}
	return setting, nil
}

func normalizeWatermark(value json.RawMessage) (json.RawMessage, error) {
	var input struct {
		Enabled *bool   `json:"enabled"`
		Text    *string `json:"text"`
		GapX    *int    `json:"gap_x"`
		GapY    *int    `json:"gap_y"`
		Angle   *int    `json:"angle"`
	}
	decoder := json.NewDecoder(bytes.NewReader(value))
	decoder.DisallowUnknownFields()
	if !utf8.Valid(value) || !json.Valid(value) || decoder.Decode(&input) != nil ||
		input.Enabled == nil || input.Text == nil || input.GapX == nil || input.GapY == nil || input.Angle == nil {
		return nil, ErrInvalid
	}
	if len(*input.Text) > 512 || utf8.RuneCountInString(*input.Text) > 120 ||
		*input.GapX < 0 || *input.GapX > 500 || *input.GapY < 0 || *input.GapY > 500 || *input.Angle < -90 || *input.Angle > 90 {
		return nil, ErrInvalid
	}
	for _, r := range *input.Text {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' {
			return nil, ErrInvalid
		}
	}
	return json.Marshal(WatermarkConfig{
		Enabled: *input.Enabled,
		Text:    *input.Text,
		GapX:    *input.GapX,
		GapY:    *input.GapY,
		Angle:   *input.Angle,
	})
}
