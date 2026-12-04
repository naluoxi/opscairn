package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

var (
	ErrAppearanceInvalid  = errors.New("外观设置无效")
	ErrAppearanceTooLarge = errors.New("图片超过外观设置限额")
	ErrAppearanceNotFound = errors.New("外观图片不存在")
	appearanceDecodeSlots = make(chan struct{}, 2)
)

var appearanceSlots = []string{"avatar", "page", "workspace", "terminal"}
var mobileAppearanceSlots = []string{"mobile_page", "mobile_workspace", "mobile_terminal"}

const maxPageMaskOpacity = 80

type AppearanceOpacities struct {
	PageMaskOpacity      int `json:"page_mask_opacity"`
	WorkspaceMaskOpacity int `json:"workspace_mask_opacity"`
	TerminalMaskOpacity  int `json:"terminal_mask_opacity"`
	PageTextOpacity      int `json:"page_text_opacity"`
	WorkspaceTextOpacity int `json:"workspace_text_opacity"`
	TerminalTextOpacity  int `json:"terminal_text_opacity"`
}

type AppearanceMedia struct {
	ID        string `json:"id"`
	URL       string `json:"url"`
	MediaType string `json:"media_type"`
	Width     int    `json:"width"`
	Height    int    `json:"height"`
	SizeBytes int    `json:"size_bytes"`
}

type Appearance struct {
	Version idgen.Long `json:"version"`
	AppearanceOpacities
	Mobile       AppearanceOpacities         `json:"mobile"`
	PrimaryColor string                      `json:"primary_color"`
	Media        map[string]*AppearanceMedia `json:"media"`
}

type AppearanceUpdate struct {
	Version idgen.Long
	AppearanceOpacities
	Mobile       *AppearanceOpacities
	PrimaryColor string
	Media        map[string]string
}

func normalizeAppearanceColor(value string) (string, error) {
	if value == "" {
		return "", nil
	}
	if len(value) != 7 || value[0] != '#' {
		return "", ErrAppearanceInvalid
	}
	for _, character := range value[1:] {
		if !((character >= '0' && character <= '9') || (character >= 'a' && character <= 'f') || (character >= 'A' && character <= 'F')) {
			return "", ErrAppearanceInvalid
		}
	}
	return strings.ToLower(value), nil
}

func defaultAppearance() Appearance {
	opacities := AppearanceOpacities{
		PageMaskOpacity: maxPageMaskOpacity, WorkspaceMaskOpacity: 80, TerminalMaskOpacity: 80,
		PageTextOpacity: 100, WorkspaceTextOpacity: 100, TerminalTextOpacity: 100,
	}
	return Appearance{
		AppearanceOpacities: opacities,
		Mobile:              opacities,
		Media: map[string]*AppearanceMedia{
			"avatar": nil, "page": nil, "workspace": nil, "terminal": nil,
			"mobile_page": nil, "mobile_workspace": nil, "mobile_terminal": nil,
		},
	}
}

func opacityValues(value AppearanceOpacities) []int {
	return []int{value.PageMaskOpacity, value.WorkspaceMaskOpacity, value.TerminalMaskOpacity,
		value.PageTextOpacity, value.WorkspaceTextOpacity, value.TerminalTextOpacity}
}

func (s *Service) appearanceUser(ctx context.Context, actor *User, token string) error {
	if actor == nil || actor.ID <= 0 {
		return ErrPreferencesDenied
	}
	current, err := s.ResolveSession(ctx, token)
	if err != nil {
		return err
	}
	if current.ID != actor.ID {
		return ErrInvalidCredentials
	}
	return nil
}

func readAppearance(ctx context.Context, tx *sql.Tx, user idgen.ID) (Appearance, error) {
	value := defaultAppearance()
	err := tx.QueryRowContext(ctx, `SELECT version,page_mask_opacity,workspace_mask_opacity,terminal_mask_opacity,
page_text_opacity,workspace_text_opacity,terminal_text_opacity,primary_color,
mobile_page_mask_opacity,mobile_workspace_mask_opacity,mobile_terminal_mask_opacity,
mobile_page_text_opacity,mobile_workspace_text_opacity,mobile_terminal_text_opacity
FROM user_appearance WHERE user_id=$1`, user).
		Scan(&value.Version, &value.PageMaskOpacity, &value.WorkspaceMaskOpacity, &value.TerminalMaskOpacity,
			&value.PageTextOpacity, &value.WorkspaceTextOpacity, &value.TerminalTextOpacity, &value.PrimaryColor,
			&value.Mobile.PageMaskOpacity, &value.Mobile.WorkspaceMaskOpacity, &value.Mobile.TerminalMaskOpacity,
			&value.Mobile.PageTextOpacity, &value.Mobile.WorkspaceTextOpacity, &value.Mobile.TerminalTextOpacity)
	if errors.Is(err, sql.ErrNoRows) {
		return value, nil
	}
	if err != nil {
		return Appearance{}, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT slot,id::text,media_type,width,height,octet_length(data)
FROM user_appearance_media WHERE user_id=$1`, user)
	if err != nil {
		return Appearance{}, err
	}
	defer rows.Close()
	for rows.Next() {
		var slot string
		media := &AppearanceMedia{}
		if err := rows.Scan(&slot, &media.ID, &media.MediaType, &media.Width, &media.Height, &media.SizeBytes); err != nil {
			return Appearance{}, err
		}
		media.URL = "/api/account/appearance/media/" + media.ID
		value.Media[slot] = media
	}
	return value, rows.Err()
}

func (s *Service) Appearance(ctx context.Context, actor *User) (Appearance, error) {
	if actor == nil || actor.ID <= 0 {
		return Appearance{}, ErrPreferencesDenied
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return Appearance{}, err
	}
	defer tx.Rollback()
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM users WHERE id=$1 AND enabled)", actor.ID).Scan(&enabled); err != nil {
		return Appearance{}, err
	}
	if !enabled {
		return Appearance{}, ErrPreferencesDenied
	}
	value, err := readAppearance(ctx, tx, actor.ID)
	if err != nil {
		return Appearance{}, err
	}
	return value, tx.Commit()
}

func (s *Service) PutAppearance(ctx context.Context, actor *User, token string, input AppearanceUpdate, files map[string][]byte) (Appearance, error) {
	if err := s.appearanceUser(ctx, actor, token); err != nil {
		return Appearance{}, err
	}
	slots := appearanceSlots
	opacities := opacityValues(input.AppearanceOpacities)
	if input.Mobile != nil {
		slots = append(slots, mobileAppearanceSlots...)
		opacities = append(opacities, opacityValues(*input.Mobile)...)
	}
	if input.Version < 0 || len(input.Media) != len(slots) {
		return Appearance{}, ErrAppearanceInvalid
	}
	if input.PageMaskOpacity > maxPageMaskOpacity || (input.Mobile != nil && input.Mobile.PageMaskOpacity > maxPageMaskOpacity) {
		return Appearance{}, ErrAppearanceInvalid
	}
	color, err := normalizeAppearanceColor(input.PrimaryColor)
	if err != nil {
		return Appearance{}, err
	}
	input.PrimaryColor = color
	for _, value := range opacities {
		if value < 0 || value > 100 {
			return Appearance{}, ErrAppearanceInvalid
		}
	}
	replacements := 0
	for _, slot := range slots {
		_, present := files[slot]
		switch input.Media[slot] {
		case "keep", "remove":
			if present {
				return Appearance{}, ErrAppearanceInvalid
			}
		case "replace":
			if !present {
				return Appearance{}, ErrAppearanceInvalid
			}
			replacements++
		default:
			return Appearance{}, ErrAppearanceInvalid
		}
	}
	if len(files) != replacements {
		return Appearance{}, ErrAppearanceInvalid
	}
	normalized := make(map[string]normalizedAppearanceImage, replacements)
	if replacements > 0 {
		err := func() error {
			select {
			case appearanceDecodeSlots <- struct{}{}:
				defer func() { <-appearanceDecodeSlots }()
			case <-ctx.Done():
				return ctx.Err()
			}
			if err := s.appearanceUser(ctx, actor, token); err != nil {
				return err
			}
			for _, slot := range slots {
				if input.Media[slot] != "replace" {
					continue
				}
				if err := ctx.Err(); err != nil {
					return err
				}
				image, err := normalizeAppearanceImage(slot, files[slot])
				if err != nil {
					return err
				}
				normalized[slot] = image
			}
			return nil
		}()
		if err != nil {
			return Appearance{}, err
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Appearance{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Appearance{}, ErrInvalidCredentials
		}
		return Appearance{}, err
	}
	var expires time.Time
	var revoked sql.NullTime
	if err := tx.QueryRowContext(ctx, "SELECT expires_at,revoked_at FROM sessions WHERE id=$1 AND user_id=$2 FOR SHARE", secrets.Hash(token), actor.ID).Scan(&expires, &revoked); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Appearance{}, ErrInvalidCredentials
		}
		return Appearance{}, err
	}
	if revoked.Valid || !time.Now().Before(expires) {
		return Appearance{}, ErrInvalidCredentials
	}
	var current idgen.Long
	err = tx.QueryRowContext(ctx, "SELECT version FROM user_appearance WHERE user_id=$1 FOR UPDATE", actor.ID).Scan(&current)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Appearance{}, err
	}
	if current != input.Version {
		return Appearance{}, ErrPreferencesConflict
	}
	previous, err := readAppearance(ctx, tx, actor.ID)
	if err != nil {
		return Appearance{}, err
	}
	args := []any{actor.ID, input.PageMaskOpacity, input.WorkspaceMaskOpacity, input.TerminalMaskOpacity,
		input.PageTextOpacity, input.WorkspaceTextOpacity, input.TerminalTextOpacity, input.PrimaryColor, input.Version}
	var row *sql.Row
	if current == 0 {
		row = tx.QueryRowContext(ctx, `INSERT INTO user_appearance
(user_id,page_mask_opacity,workspace_mask_opacity,terminal_mask_opacity,page_text_opacity,workspace_text_opacity,terminal_text_opacity,primary_color)
VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(user_id) DO NOTHING RETURNING version`, args[:8]...)
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE user_appearance SET version=version+1,page_mask_opacity=$2,
workspace_mask_opacity=$3,terminal_mask_opacity=$4,page_text_opacity=$5,workspace_text_opacity=$6,terminal_text_opacity=$7,primary_color=$8
WHERE user_id=$1 AND version=$9 RETURNING version`, args...)
	}
	var next idgen.Long
	if err := row.Scan(&next); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Appearance{}, ErrPreferencesConflict
		}
		return Appearance{}, err
	}
	if mobile := input.Mobile; mobile != nil {
		if _, err := tx.ExecContext(ctx, `UPDATE user_appearance SET
mobile_page_mask_opacity=$2,mobile_workspace_mask_opacity=$3,mobile_terminal_mask_opacity=$4,
mobile_page_text_opacity=$5,mobile_workspace_text_opacity=$6,mobile_terminal_text_opacity=$7
WHERE user_id=$1`, actor.ID, mobile.PageMaskOpacity, mobile.WorkspaceMaskOpacity, mobile.TerminalMaskOpacity,
			mobile.PageTextOpacity, mobile.WorkspaceTextOpacity, mobile.TerminalTextOpacity); err != nil {
			return Appearance{}, err
		}
	}
	var changed []string
	for _, slot := range slots {
		switch input.Media[slot] {
		case "remove":
			if _, err := tx.ExecContext(ctx, "DELETE FROM user_appearance_media WHERE user_id=$1 AND slot=$2", actor.ID, slot); err != nil {
				return Appearance{}, err
			}
			if previous.Media[slot] != nil {
				changed = append(changed, slot)
			}
		case "replace":
			image := normalized[slot]
			if _, err := tx.ExecContext(ctx, `INSERT INTO user_appearance_media(user_id,slot,id,media_type,width,height,data)
VALUES($1,$2,$3,$4,$5,$6,$7) ON CONFLICT(user_id,slot) DO UPDATE SET
id=EXCLUDED.id,media_type=EXCLUDED.media_type,width=EXCLUDED.width,height=EXCLUDED.height,data=EXCLUDED.data`,
				actor.ID, slot, uuid.NewString(), image.MediaType, image.Width, image.Height, image.Data); err != nil {
				return Appearance{}, err
			}
			changed = append(changed, slot)
		}
	}
	fields := []string{"page_mask_opacity", "workspace_mask_opacity", "terminal_mask_opacity", "page_text_opacity", "workspace_text_opacity", "terminal_text_opacity"}
	before := opacityValues(previous.AppearanceOpacities)
	if input.Mobile != nil {
		before = append(before, opacityValues(previous.Mobile)...)
		for _, field := range fields {
			fields = append(fields, "mobile_"+field)
		}
	}
	for i, field := range fields {
		if before[i] != opacities[i] {
			changed = append(changed, field)
		}
	}
	if previous.PrimaryColor != input.PrimaryColor {
		changed = append(changed, "primary_color")
	}
	if err := s.AuditEventInTx(ctx, tx, username, "user.appearance.update", fmt.Sprint(actor.ID), AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "user",
		ResourceName: username, UserName: username, Revision: next, ChangedFields: changed,
	}); err != nil {
		return Appearance{}, err
	}
	value, err := readAppearance(ctx, tx, actor.ID)
	if err != nil {
		return Appearance{}, err
	}
	if err := tx.Commit(); err != nil {
		return Appearance{}, err
	}
	return value, nil
}

func (s *Service) AppearanceMedia(ctx context.Context, actor *User, id string) (AppearanceMedia, []byte, error) {
	if actor == nil || actor.ID <= 0 {
		return AppearanceMedia{}, nil, ErrPreferencesDenied
	}
	parsed, err := uuid.Parse(id)
	if err != nil {
		return AppearanceMedia{}, nil, ErrAppearanceNotFound
	}
	var media AppearanceMedia
	var data []byte
	err = s.db.QueryRowContext(ctx, `SELECT m.id::text,m.media_type,m.width,m.height,octet_length(m.data),m.data
FROM user_appearance_media m JOIN users u ON u.id=m.user_id
WHERE m.user_id=$1 AND m.id=$2 AND u.enabled`, actor.ID, parsed.String()).
		Scan(&media.ID, &media.MediaType, &media.Width, &media.Height, &media.SizeBytes, &data)
	if errors.Is(err, sql.ErrNoRows) {
		return AppearanceMedia{}, nil, ErrAppearanceNotFound
	}
	media.URL = "/api/account/appearance/media/" + media.ID
	return media, data, err
}
