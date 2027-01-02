package operation

import (
	"context"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type conversationObserver struct {
	user, conversation idgen.ID
	token              string
}

// ObserveConversation tracks only authenticated, open progress streams.
// Registration is never an authorization decision. Only already-dispatched
// public jobs and their completion callbacks may use a live peer.
func (s *ExecutionService) ObserveConversation(actor *auth.User, conversation idgen.ID, token string) func() {
	o := &conversationObserver{actor.ID, conversation, token}
	s.mu.Lock()
	if s.observers == nil {
		s.observers = make(map[*conversationObserver]struct{})
	}
	s.observers[o] = struct{}{}
	s.mu.Unlock()
	return func() {
		s.mu.Lock()
		delete(s.observers, o)
		s.mu.Unlock()
	}
}

func (s *ExecutionService) jobLogin(ctx context.Context, owner executionOwner) string {
	if owner.conversation == 0 || owner.direct != nil || s.audit == nil || s.identity(ctx, owner.actor, owner.token) == nil {
		return owner.token
	}
	s.mu.Lock()
	var peers []string
	for o := range s.observers {
		if o.user == owner.actor.ID && o.conversation == owner.conversation && o.token != owner.token {
			peers = append(peers, o.token)
		}
	}
	s.mu.Unlock()
	for _, token := range peers {
		if _, _, err := s.mode(ctx, owner.actor, token, owner.conversation); err == nil {
			return token
		}
	}
	return owner.token
}
