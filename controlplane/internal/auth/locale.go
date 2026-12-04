package auth

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

const DefaultLocale = "zh-CN"

var localeLanguageNames = map[string]string{
	DefaultLocale: "Simplified Chinese",
	"en-US":       "American English",
	"zh-TW":       "Traditional Chinese (Taiwan)",
	"ja-JP":       "Japanese",
	"ko-KR":       "Korean",
	"es-ES":       "Spanish (Spain)",
	"pt-BR":       "Brazilian Portuguese",
	"fr-FR":       "French",
	"de-DE":       "German",
}

func ValidLocale(locale string) bool {
	_, ok := localeLanguageNames[locale]
	return ok
}

// LocaleLanguageName returns the English name of the UI language, using the UI default for unknown locales.
func LocaleLanguageName(locale string) string {
	if name, ok := localeLanguageNames[locale]; ok {
		return name
	}
	return localeLanguageNames[DefaultLocale]
}

type loginLocaleKey struct{}

// WithLoginLocale records a choice for this authentication attempt only. Only
// creating a verified session can persist it.
func WithLoginLocale(ctx context.Context, locale string) context.Context {
	if !ValidLocale(locale) {
		return ctx
	}
	return context.WithValue(ctx, loginLocaleKey{}, locale)
}

func chosenLoginLocale(ctx context.Context) string {
	value, _ := ctx.Value(loginLocaleKey{}).(string)
	return value
}

func recordLoginLocale(ctx context.Context, tx *sql.Tx, user *User) error {
	if choice := chosenLoginLocale(ctx); choice != "" {
		if err := writeLocale(ctx, tx, user.ID, choice); err != nil {
			return err
		}
		user.Locale, user.LocaleUnset = choice, false
		return nil
	}
	err := tx.QueryRowContext(ctx, `SELECT locale FROM user_locale_preferences WHERE user_id=$1`, user.ID).Scan(&user.Locale)
	user.LocaleUnset = errors.Is(err, sql.ErrNoRows)
	if user.LocaleUnset {
		user.Locale = DefaultLocale
		return nil
	}
	return err
}

func writeLocale(ctx context.Context, tx *sql.Tx, id idgen.ID, locale string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO user_locale_preferences(user_id,locale) VALUES($1,$2)
ON CONFLICT(user_id) DO UPDATE SET locale=EXCLUDED.locale`, id, locale)
	return err
}

// PutLocale is bound to the request's actual session and the identity shown in
// the initiating tab. The latter can differ if another tab replaced its cookie.
func (s *Service) PutLocale(ctx context.Context, actor *User, token string, expected idgen.ID, locale string) error {
	_, err := s.SetLocale(ctx, actor, token, expected, locale, false)
	return err
}

// SetLocale returns the saved preference. A browser default only initializes a missing row.
func (s *Service) SetLocale(ctx context.Context, actor *User, token string, expected idgen.ID, locale string, onlyIfUnset bool) (string, error) {
	if actor == nil || actor.ID <= 0 || token == "" || expected != actor.ID {
		return "", ErrPreferencesDenied
	}
	if !ValidLocale(locale) {
		return "", ErrPreferencesInvalid
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return "", err
	}
	defer tx.Rollback()
	var username string
	err = tx.QueryRowContext(ctx, "SELECT username FROM users WHERE id=$1 AND enabled FOR SHARE", actor.ID).Scan(&username)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrPreferencesDenied
	}
	if err != nil {
		return "", err
	}
	var active bool
	err = tx.QueryRowContext(ctx, `SELECT TRUE FROM sessions
WHERE id=$1 AND user_id=$2 AND revoked_at IS NULL AND expires_at>clock_timestamp()
FOR SHARE`, secrets.Hash(token), actor.ID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) {
		return "", ErrPreferencesDenied
	}
	if err != nil {
		return "", err
	}
	if onlyIfUnset {
		err := tx.QueryRowContext(ctx, `INSERT INTO user_locale_preferences(user_id,locale) VALUES($1,$2)
ON CONFLICT (user_id) DO NOTHING RETURNING locale`, actor.ID, locale).Scan(&locale)
		if errors.Is(err, sql.ErrNoRows) {
			err = tx.QueryRowContext(ctx, `SELECT locale FROM user_locale_preferences WHERE user_id=$1`, actor.ID).Scan(&locale)
			return locale, err
		}
		if err != nil {
			return "", err
		}
	} else if err := writeLocale(ctx, tx, actor.ID, locale); err != nil {
		return "", err
	}
	if err := s.AuditEventInTx(ctx, tx, username, "user.preferences.update", fmt.Sprint(actor.ID), AuditDetail{
		ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "user",
		ResourceName: username, UserName: username, ChangedFields: []string{"locale"},
	}); err != nil {
		return "", err
	}
	return locale, tx.Commit()
}
