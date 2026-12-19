package aichat

import (
	"context"
	"fmt"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type ConversationUpdate struct {
	Title    *string `json:"title"`
	Archived *bool   `json:"archived"`
}

// Renaming and archiving change metadata only, never model history or access.
func (s *Service) UpdateConversation(ctx context.Context, actor *auth.User, conversation idgen.ID, in ConversationUpdate) error {
	if in.Title == nil && in.Archived == nil {
		return ErrInvalid
	}
	if in.Title != nil {
		title := strings.TrimSpace(*in.Title)
		if title == "" || !utf8.ValidString(title) || utf8.RuneCountInString(title) > 120 {
			return ErrInvalid
		}
		in.Title = &title
	}
	if err := s.CheckConversation(ctx, actor, conversation); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var enabled bool
	if err := tx.QueryRowContext(ctx, "SELECT enabled FROM users WHERE id=$1 FOR SHARE", actor.ID).Scan(&enabled); err != nil {
		return err
	}
	if !enabled {
		return authz.ErrDenied
	}
	var title string
	var archived bool
	if err := tx.QueryRowContext(ctx, "SELECT title,archived FROM ai_conversations WHERE id=$1 AND user_id=$2 FOR UPDATE", conversation, actor.ID).Scan(&title, &archived); err != nil {
		return authz.ErrNotFound
	}
	var running bool
	if err := tx.QueryRowContext(ctx, "SELECT EXISTS (SELECT 1 FROM ai_turns WHERE conversation_id=$1 AND status='running')", conversation).Scan(&running); err != nil {
		return err
	}
	if running {
		return ErrBusy
	}
	if in.Title != nil {
		title = *in.Title
	}
	if in.Archived != nil {
		archived = *in.Archived
	}
	if _, err := tx.ExecContext(ctx, "UPDATE ai_conversations SET title=$2,archived=$3,title_generated=title_generated OR $4,updated_at=now() WHERE id=$1", conversation, title, archived, in.Title != nil); err != nil {
		return err
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.conversation.update", fmt.Sprint(conversation), auth.UserAudit(actor.ID, "succeeded", fmt.Sprintf("renamed=%t archived=%t", in.Title != nil, archived))); err != nil {
		return err
	}
	return tx.Commit()
}
