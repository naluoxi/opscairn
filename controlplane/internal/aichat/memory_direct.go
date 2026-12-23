package aichat

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/memory"
)

type scopedMemory interface {
	CheckScopedRefs(context.Context, *auth.User, []idgen.ID, []idgen.ID, memory.HostScope) error
}

func (s *Service) MemoryAvailable() bool {
	if s == nil {
		return false
	}
	_, ok := s.memory.(scopedMemory)
	return ok
}

// External results carry the source type, without identifiers belonging to
// another conversation, execution turn or client.
func memoryProjection(entry memory.Entry, scope aitools.ResourceScope) memory.Entry {
	entry = entry.Unified()
	if scope != nil {
		entry.Source = memory.Source{Kind: entry.Source.Kind}
	}
	return entry
}

func memoryRefs(scope aitools.ResourceScope, entries ...memory.Entry) []aitools.Ref {
	refs := make([]aitools.Ref, 0, len(entries))
	seen := map[idgen.ID]bool{}
	addHost := func(id idgen.ID) {
		if !seen[id] {
			seen[id] = true
			refs = append(refs, aitools.Ref{Kind: "host", ID: id})
		}
	}
	for _, entry := range entries {
		refs = append(refs, aitools.Ref{Kind: "memory", ID: entry.ID})
		if scope != nil {
			if entry.HostID != nil {
				addHost(*entry.HostID)
			}
			for _, id := range entry.RelatedHostIDs {
				addHost(id)
			}
		}
	}
	return refs
}

// CheckMemory also accepts the original host refs so that delivery of an
// earlier snapshot remains subject to their current permissions.
func (s *Service) CheckMemory(ctx context.Context, actor *auth.User, refs []aitools.Ref, scope aitools.ResourceScope) error {
	if !s.MemoryAvailable() || actor == nil || scope == nil {
		return aitools.ErrContextRevoked
	}
	var ids, hosts []idgen.ID
	for _, ref := range refs {
		switch ref.Kind {
		case "memory":
			ids = append(ids, ref.ID)
		case "host":
			hosts = append(hosts, ref.ID)
		default:
			return aitools.ErrContextRevoked
		}
	}
	if err := s.memory.(scopedMemory).CheckScopedRefs(ctx, actor, ids, hosts, scope); err != nil {
		return aitools.ErrContextRevoked
	}
	return nil
}

// Disallow encoding/json's case-insensitive aliases and duplicate properties
// before handing the object to the same strict typed decoder as chat tools.
func validMemoryCall(raw json.RawMessage) bool {
	if len(raw) > 128*1024 {
		return false
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	if start, err := d.Token(); err != nil || start != json.Delim('{') {
		return false
	}
	seen := map[string]bool{}
	for d.More() {
		key, err := d.Token()
		name, _ := key.(string)
		var value json.RawMessage
		if err != nil || name == "" || strings.ToLower(name) != name || seen[name] || d.Decode(&value) != nil || string(value) == "null" {
			return false
		}
		seen[name] = true
	}
	return true
}

var errMemoryUnavailable = errors.New("记忆服务暂不可用")

// ExecuteMemory accepts only a verified principal and a server-assigned call
// ID. It has no dependency on a model, a browser login or a running AI turn.
func (s *Service) ExecuteMemory(ctx context.Context, actor *auth.User, call aitools.Call, scope aitools.ResourceScope, check func(context.Context) error) (aitools.Outcome, error) {
	var empty aitools.Outcome
	if !s.MemoryAvailable() || actor == nil || actor.ID <= 0 || scope == nil || check == nil || check(ctx) != nil {
		return empty, aitools.ErrContextRevoked
	}
	if _, err := memoryID(call.ID, false); err != nil || call.SessionToken != "" || !validMemoryCall(call.Arguments) {
		return empty, aitools.ErrInvalid
	}
	outcome, err := s.executeMemory(ctx, actor, call, memory.MCPSource(call.ID, scope, check), scope)
	switch {
	case errors.Is(err, memory.ErrNotFound), errors.Is(err, memory.ErrDenied), errors.Is(err, aitools.ErrContextRevoked):
		return empty, aitools.ErrContextRevoked
	case errors.Is(err, memory.ErrInvalid), errors.Is(err, aitools.ErrInvalid):
		return empty, aitools.ErrInvalid
	case errors.Is(err, memory.ErrConflict):
		return empty, memory.ErrConflict
	case errors.Is(err, memory.ErrOutcomeUnknown):
		return empty, memory.ErrOutcomeUnknown
	case errors.Is(err, aitools.ErrResultTooLarge):
		return empty, aitools.ErrResultTooLarge
	case err != nil:
		return empty, errMemoryUnavailable
	}
	if s.CheckMemory(ctx, actor, outcome.Refs, scope) != nil || check(ctx) != nil {
		return empty, aitools.ErrContextRevoked
	}
	return outcome, nil
}
