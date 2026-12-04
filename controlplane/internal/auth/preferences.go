package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrPreferencesDenied   = errors.New("无权访问个人偏好")
	ErrPreferencesInvalid  = errors.New("个人偏好无效")
	ErrPreferencesConflict = errors.New("个人偏好已变更，请刷新后重试")
)

type Preferences struct {
	TerminalFontFamily string     `json:"terminal_font_family"`
	TerminalFontSize   int        `json:"terminal_font_size"`
	Version            idgen.Long `json:"version"`
}

// Preferences reads only the current, enabled user's own preferences.
func (s *Service) Preferences(ctx context.Context, actor *User) (Preferences, error) {
	if actor == nil || actor.ID <= 0 {
		return Preferences{}, ErrPreferencesDenied
	}
	var preferences Preferences
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(p.terminal_font_family,'hack'),COALESCE(p.terminal_font_size,13),COALESCE(p.version,0)
FROM users u LEFT JOIN user_preferences p ON p.user_id=u.id
WHERE u.id=$1 AND u.enabled`, actor.ID).
		Scan(&preferences.TerminalFontFamily, &preferences.TerminalFontSize, &preferences.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return Preferences{}, ErrPreferencesDenied
	}
	return preferences, err
}

// PutPreferences checks the current user state and commits the versioned update
// with its audit record. Client input never selects a different user.
func (s *Service) PutPreferences(ctx context.Context, actor *User, preferences Preferences) (Preferences, error) {
	if actor == nil || actor.ID <= 0 {
		return Preferences{}, ErrPreferencesDenied
	}
	if preferences.TerminalFontSize < 10 || preferences.TerminalFontSize > 32 || preferences.Version < 0 {
		return Preferences{}, ErrPreferencesInvalid
	}
	switch preferences.TerminalFontFamily {
	case "hack", "fira-code", "jetbrains-mono":
	default:
		return Preferences{}, ErrPreferencesInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return Preferences{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Preferences{}, ErrPreferencesDenied
		}
		return Preferences{}, err
	}
	previous := Preferences{TerminalFontFamily: "hack", TerminalFontSize: 13}
	err = tx.QueryRowContext(ctx, `
SELECT terminal_font_family,terminal_font_size,version FROM user_preferences
WHERE user_id=$1 FOR UPDATE`, actor.ID).
		Scan(&previous.TerminalFontFamily, &previous.TerminalFontSize, &previous.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Preferences{}, err
	}
	if previous.Version != preferences.Version {
		return Preferences{}, ErrPreferencesConflict
	}
	var row *sql.Row
	if preferences.Version == 0 {
		row = tx.QueryRowContext(ctx, `
INSERT INTO user_preferences (user_id,terminal_font_family,terminal_font_size,version) VALUES ($1,$2,$3,1)
ON CONFLICT (user_id) DO NOTHING
RETURNING terminal_font_family,terminal_font_size,version`, actor.ID, preferences.TerminalFontFamily, preferences.TerminalFontSize)
	} else {
		row = tx.QueryRowContext(ctx, `
UPDATE user_preferences SET terminal_font_family=$2,terminal_font_size=$3,version=version+1
WHERE user_id=$1 AND version=$4
RETURNING terminal_font_family,terminal_font_size,version`, actor.ID, preferences.TerminalFontFamily, preferences.TerminalFontSize, preferences.Version)
	}
	var saved Preferences
	if err := row.Scan(&saved.TerminalFontFamily, &saved.TerminalFontSize, &saved.Version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return Preferences{}, ErrPreferencesConflict
		}
		return Preferences{}, err
	}
	var changed []string
	if previous.TerminalFontFamily != saved.TerminalFontFamily {
		changed = append(changed, "terminal_font_family")
	}
	if previous.TerminalFontSize != saved.TerminalFontSize {
		changed = append(changed, "terminal_font_size")
	}
	if err := s.AuditEventInTx(ctx, tx, username, "user.preferences.update", fmt.Sprint(actor.ID), AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded",
		ResourceType: "user", ResourceName: username, UserName: username,
		Revision: saved.Version, ChangedFields: changed,
	}); err != nil {
		return Preferences{}, err
	}
	if err := tx.Commit(); err != nil {
		return Preferences{}, err
	}
	return saved, nil
}
