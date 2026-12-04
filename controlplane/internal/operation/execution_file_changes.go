package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/proto/execution"
)

type ExecutionFileChange struct {
	OperationID idgen.ID      `json:"operation_id"`
	AssetID     idgen.ID      `json:"asset_id"`
	AssetName   string        `json:"asset_name"`
	Path        string        `json:"path"`
	Before      string        `json:"before"`
	After       string        `json:"after"`
	NetKnown    bool          `json:"net_known"`
	Added       *int          `json:"added,omitempty"`
	Removed     *int          `json:"removed,omitempty"`
	Undo        *FileUndoView `json:"undo,omitempty"`
}

type fileChangeReceipt struct {
	id, session, asset  idgen.ID
	request, result     []byte
	resource, transport string
}

type fileChangeKey struct {
	asset                 idgen.ID
	agent, instance, path string
}

type fileChangeChain struct {
	change ExecutionFileChange
	last   *execution.FileSnapshot
}

// FileChanges projects confirmed file-tool effects, never model summaries or
// proposed edits. Missing version evidence keeps a traceable diff without a
// net count; it cannot turn an external change into an attributed tool effect.
func (s *ExecutionService) FileChanges(ctx context.Context, actor *auth.User, conversation, turnID idgen.ID) ([]ExecutionFileChange, error) {
	if s == nil || s.vault == nil || s.access == nil || actor == nil || actor.ID <= 0 {
		return nil, authz.ErrDenied
	}
	ended, err := s.fileChangeTurnEnded(ctx, actor, conversation, turnID)
	if err != nil {
		return nil, err
	}
	changes := []ExecutionFileChange{}
	if !ended {
		return changes, nil
	}
	rows, err := s.db.QueryContext(ctx, `SELECT o.id,o.execution_session_id,e.resource_id,e.resource_kind,e.transport,o.encrypted_request,o.encrypted_result
FROM execution_operations o JOIN ai_tool_calls tc ON tc.id=o.tool_id JOIN ai_turns t ON t.id=tc.turn_id
JOIN execution_sessions e ON e.id=o.execution_session_id
WHERE t.id=$1 AND t.conversation_id=$2 AND t.user_id=$3 AND t.status<>'running'
AND o.conversation_id=$2 AND o.user_id=$3 AND e.conversation_id=$2 AND e.user_id=$3
AND o.action='edit_file' AND o.status='completed' AND o.decision='allowed' AND o.finished_at IS NOT NULL
ORDER BY o.finished_at,o.id`, turnID, conversation, actor.ID)
	if err != nil {
		return nil, err
	}
	receipts := []fileChangeReceipt{}
	for rows.Next() {
		var receipt fileChangeReceipt
		if err := rows.Scan(&receipt.id, &receipt.session, &receipt.asset, &receipt.resource, &receipt.transport, &receipt.request, &receipt.result); err != nil {
			rows.Close()
			return nil, err
		}
		receipts = append(receipts, receipt)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return nil, err
	}
	chains := []fileChangeChain{}
	indices := map[fileChangeKey]int{}
	assets := map[idgen.ID]bool{}
	for _, receipt := range receipts {
		if receipt.resource != "host" || receipt.transport != "agent" {
			continue
		}
		if allowed, err := s.access.CanAccessHost(ctx, actor, receipt.asset); err != nil {
			return nil, err
		} else if !allowed {
			continue
		}
		assets[receipt.asset] = true
		plain, err := s.vault.Open(operationAAD(receipt.id), receipt.request)
		if err != nil {
			return nil, err
		}
		var sealed sealedExecution
		err = json.Unmarshal(plain, &sealed)
		clear(plain)
		if err != nil {
			return nil, err
		}
		if sealed.Action != "edit_file" || sealed.HostManagement == nil || sealed.HostManagement.File == nil ||
			sealed.Binding.ID != receipt.session || sealed.Binding.Resource.Kind != "host" || sealed.Binding.Resource.ID != receipt.asset ||
			sealed.Binding.Transport != "agent" || sealed.Binding.AgentID == "" || sealed.Binding.Instance == "" {
			return nil, ErrExecution
		}
		plain, err = s.vault.Open("execution-result:"+fmt.Sprint(receipt.id), receipt.result)
		if err != nil {
			return nil, err
		}
		var result struct {
			ExecutionID  idgen.ID                `json:"execution_id"`
			Status       string                  `json:"status"`
			OutcomeKnown bool                    `json:"outcome_known"`
			Changed      bool                    `json:"changed"`
			FileSnapshot *execution.FileSnapshot `json:"file_snapshot"`
		}
		err = json.Unmarshal(plain, &result)
		clear(plain)
		if err != nil {
			return nil, err
		}
		if result.ExecutionID != receipt.id || result.Status != "completed" || !result.OutcomeKnown || !result.Changed {
			continue
		}
		before := sealed.HostManagement.File
		after := sealed.Request.Content
		known := sealed.HostManagement.After != nil
		if known {
			if !confirmedFileEditSnapshot(sealed, result.FileSnapshot) {
				continue
			}
			after = *sealed.HostManagement.After
		} else {
			// V6 receipts do not prove the post-publish identity needed for a chain.
			result.FileSnapshot = nil
		}
		if len(before.Content) > execution.MaxFileBytes || len(after) > execution.MaxFileBytes || !utf8.ValidString(before.Content) || !utf8.ValidString(after) {
			return nil, ErrExecution
		}
		if before.Content == after {
			continue
		}
		key := fileChangeKey{asset: receipt.asset, agent: sealed.Binding.AgentID, instance: sealed.Binding.Instance, path: before.Path}
		index, exists := indices[key]
		if !exists {
			index = len(chains)
			indices[key] = index
			chains = append(chains, fileChangeChain{change: ExecutionFileChange{
				AssetID: receipt.asset, AssetName: sealed.Binding.Name, Path: before.Path, Before: before.Content, NetKnown: known,
			}})
		} else if chains[index].last == nil || *chains[index].last != *before {
			chains[index].change.Before = before.Content
			chains[index].change.NetKnown = false
		}
		chain := &chains[index]
		chain.change.OperationID, chain.change.After = receipt.id, after
		chain.change.AssetName = sealed.Binding.Name
		chain.change.NetKnown = chain.change.NetKnown && known
		chain.last = result.FileSnapshot
	}
	for _, chain := range chains {
		change := chain.change
		if change.NetKnown {
			if change.Before == change.After {
				continue
			}
			added, removed := fileChangeLineCounts(change.Before, change.After)
			change.Added, change.Removed = &added, &removed
		}
		changes = append(changes, change)
	}
	ended, err = s.fileChangeTurnEnded(ctx, actor, conversation, turnID)
	if err != nil {
		return nil, err
	}
	if !ended {
		return []ExecutionFileChange{}, nil
	}
	for asset := range assets {
		if allowed, err := s.access.CanAccessHost(ctx, actor, asset); err != nil {
			return nil, err
		} else if !allowed {
			changes = slices.DeleteFunc(changes, func(change ExecutionFileChange) bool {
				return change.AssetID == asset
			})
		}
	}
	if err := s.attachFileUndos(ctx, actor, conversation, changes); err != nil {
		return nil, err
	}
	return changes, nil
}

func (s *ExecutionService) fileChangeTurnEnded(ctx context.Context, actor *auth.User, conversation, turnID idgen.ID) (bool, error) {
	var status string
	var enabled bool
	err := s.db.QueryRowContext(ctx, `SELECT t.status,u.enabled FROM ai_turns t
JOIN ai_conversations c ON c.id=t.conversation_id JOIN users u ON u.id=c.user_id
WHERE t.id=$1 AND c.id=$2 AND t.user_id=$3 AND c.user_id=$3`, turnID, conversation, actor.ID).Scan(&status, &enabled)
	if errors.Is(err, sql.ErrNoRows) {
		return false, authz.ErrNotFound
	}
	if err != nil {
		return false, err
	}
	if !enabled {
		return false, authz.ErrDenied
	}
	return status != "running", nil
}

func fileChangeLineCounts(before, after string) (added, removed int) {
	lines := func(text string) []string {
		if text == "" {
			return nil
		}
		items := strings.SplitAfter(text, "\n")
		if items[len(items)-1] == "" {
			items = items[:len(items)-1]
		}
		return items
	}
	left, right := lines(before), lines(after)
	for len(left) > 0 && len(right) > 0 && left[0] == right[0] {
		left, right = left[1:], right[1:]
	}
	for len(left) > 0 && len(right) > 0 && left[len(left)-1] == right[len(right)-1] {
		left, right = left[:len(left)-1], right[:len(right)-1]
	}
	row := make([]int, len(right)+1)
	for _, line := range left {
		previous := 0
		for index, other := range right {
			above := row[index+1]
			if line == other {
				row[index+1] = previous + 1
			} else if row[index] > above {
				row[index+1] = row[index]
			}
			previous = above
		}
	}
	common := row[len(right)]
	return len(right) - common, len(left) - common
}
