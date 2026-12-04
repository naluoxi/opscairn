package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type AIPreferences struct {
	RunningInputMode string     `json:"running_input_mode"`
	Version          idgen.Long `json:"version"`
}

func (s *Service) AIPreferences(ctx context.Context, actor *User) (AIPreferences, error) {
	if actor == nil || actor.ID <= 0 {
		return AIPreferences{}, ErrPreferencesDenied
	}
	var value AIPreferences
	err := s.db.QueryRowContext(ctx, `
SELECT COALESCE(p.running_input_mode,'steer'),COALESCE(p.version,0)
FROM users u LEFT JOIN user_ai_preferences p ON p.user_id=u.id
WHERE u.id=$1 AND u.enabled`, actor.ID).Scan(&value.RunningInputMode, &value.Version)
	if errors.Is(err, sql.ErrNoRows) {
		return AIPreferences{}, ErrPreferencesDenied
	}
	return value, err
}

func (s *Service) PutAIPreferences(ctx context.Context, actor *User, value AIPreferences) (AIPreferences, error) {
	if actor == nil || actor.ID <= 0 {
		return AIPreferences{}, ErrPreferencesDenied
	}
	if (value.RunningInputMode != "steer" && value.RunningInputMode != "queue") || value.Version < 0 {
		return AIPreferences{}, ErrPreferencesInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return AIPreferences{}, err
	}
	defer tx.Rollback()
	var username string
	if err := tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled FOR SHARE", actor.ID).Scan(&username); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AIPreferences{}, ErrPreferencesDenied
		}
		return AIPreferences{}, err
	}
	previous := AIPreferences{RunningInputMode: "steer"}
	err = tx.QueryRowContext(ctx, `SELECT running_input_mode,version FROM user_ai_preferences
WHERE user_id=$1 FOR UPDATE`, actor.ID).Scan(&previous.RunningInputMode, &previous.Version)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return AIPreferences{}, err
	}
	if previous.Version != value.Version {
		return AIPreferences{}, ErrPreferencesConflict
	}
	var row *sql.Row
	if value.Version == 0 {
		row = tx.QueryRowContext(ctx, `INSERT INTO user_ai_preferences(user_id,running_input_mode,version)
VALUES($1,$2,1) ON CONFLICT(user_id) DO NOTHING RETURNING running_input_mode,version`, actor.ID, value.RunningInputMode)
	} else {
		row = tx.QueryRowContext(ctx, `UPDATE user_ai_preferences SET running_input_mode=$2,version=version+1
WHERE user_id=$1 AND version=$3 RETURNING running_input_mode,version`, actor.ID, value.RunningInputMode, value.Version)
	}
	var saved AIPreferences
	if err := row.Scan(&saved.RunningInputMode, &saved.Version); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return AIPreferences{}, ErrPreferencesConflict
		}
		return AIPreferences{}, err
	}
	var changed []string
	if previous.RunningInputMode != saved.RunningInputMode {
		changed = append(changed, "running_input_mode")
	}
	if err := s.AuditEventInTx(ctx, tx, username, "user.preferences.update", fmt.Sprint(actor.ID), AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded",
		ResourceType: "user", ResourceName: username, UserName: username,
		Revision: saved.Version, ChangedFields: changed,
	}); err != nil {
		return AIPreferences{}, err
	}
	if err := tx.Commit(); err != nil {
		return AIPreferences{}, err
	}
	return saved, nil
}
