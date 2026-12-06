package auth

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

var (
	ErrProfileInvalid      = errors.New("登录名须以字母或数字开头，使用 2–64 位字母、数字、点、下划线或短横线")
	ErrProfileNickname     = errors.New("昵称最多 64 个字符，且不能包含换行或控制字符")
	ErrProfileUsernameUsed = errors.New("该登录名已被使用")
)

var usernamePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]{1,63}$`)

func ValidUsername(username string) bool { return usernamePattern.MatchString(username) }

type ProfileUpdate struct {
	Reauthentication
	Username *string `json:"username"`
	Nickname *string `json:"nickname"`
}

func (s *Service) UpdateProfile(ctx context.Context, id idgen.ID, token string, update ProfileUpdate) (*User, error) {
	if (update.Username == nil) == (update.Nickname == nil) {
		return nil, ErrProfileInvalid
	}
	var nickname string
	if update.Username != nil {
		if !ValidUsername(*update.Username) {
			return nil, ErrProfileInvalid
		}
		if err := s.limitInlineProof(ctx, id, update.Reauthentication); err != nil {
			return nil, err
		}
	} else {
		nickname = strings.TrimSpace(*update.Nickname)
		if utf8.RuneCountInString(nickname) > 64 || strings.IndexFunc(*update.Nickname, func(r rune) bool {
			return unicode.IsControl(r) || unicode.In(r, unicode.Zl, unicode.Zp)
		}) >= 0 {
			return nil, ErrProfileNickname
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	u, err := s.sessionAccount(ctx, tx, id, token)
	if err != nil {
		return nil, err
	}
	if update.Username != nil {
		if u.Username == *update.Username {
			return &u.User, nil
		}
		if err := s.verifyAction(ctx, tx, u, token, actionScope(changeUsername, token, *update.Username), update.Reauthentication); err != nil {
			return nil, err
		}
		_, err = tx.ExecContext(ctx, `UPDATE users SET username=$2,security_version=security_version+1,
security_changed_at=clock_timestamp() WHERE id=$1`, id, *update.Username)
		var pg *pgconn.PgError
		if errors.As(err, &pg) && pg.Code == "23505" && pg.ConstraintName == "users_username_key" {
			return nil, ErrProfileUsernameUsed
		}
		if err != nil {
			return nil, err
		}
		err = s.AuditEventInTx(ctx, tx, u.Username, "auth.profile.username", fmt.Sprint(u.ID), AuditDetail{
			ActorID: u.ID, ActorType: "user", Outcome: "succeeded", ChangeKind: "username_changed",
			ResourceType: "user", PreviousResourceName: u.Username, ResourceName: *update.Username, UserName: *update.Username,
		})
		u.Username = *update.Username
	} else {
		if u.Nickname == nickname {
			return &u.User, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE users SET nickname=$2 WHERE id=$1`, id, nickname); err != nil {
			return nil, err
		}
		err = s.securityAudit(ctx, tx, &u.User, "auth.profile.nickname", "nickname_changed")
		u.Nickname = nickname
	}
	if err != nil {
		return nil, err
	}
	if err := securityCommit(tx); err != nil {
		return nil, err
	}
	return &u.User, nil
}
