package operation

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"path"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/fileaccess"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/personalspace"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
)

type PersonalSelection struct {
	Path      string `json:"path"`
	Version   string `json:"version"`
	Directory bool   `json:"directory"`
}

const accessRequest = "personal_request_access"

// A picker decision belongs to a live interactive call, its browser login and
// its conversation. A steering message invalidates the outstanding request.
const livePersonalCall = ` FROM ai_tool_calls tc JOIN ai_turns t ON t.id=tc.turn_id
 JOIN ai_conversations c ON c.id=t.conversation_id
 WHERE tc.id=$1 AND c.id=$2 AND c.user_id=$3 AND t.user_id=$3 AND c.tool_version IN ($4,$6)
 AND tc.name=$5 AND tc.status='running' AND t.source='user' AND t.status='running' AND NOT c.archived
 AND NOT EXISTS (SELECT 1 FROM ai_user_messages m WHERE m.target_turn_id=t.id AND m.mode='steer' AND m.status IN ('pending','included'))`

func (s *ExecutionService) checkPersonalCall(ctx context.Context, actor *auth.User, conversation, tool idgen.ID, action string) error {
	var valid bool
	if err := s.db.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1"+livePersonalCall+")", tool, conversation, actor.ID, PersonalCopyToolVersion, action, InlineSessionToolVersion).Scan(&valid); err != nil {
		return err
	}
	if !valid {
		return ErrExecution
	}
	return s.authorizeCopySpace(ctx, actor)
}

func pickerView(tool idgen.ID, expires time.Time) ApprovalView {
	return ApprovalView{ID: tool, ToolID: tool, Action: accessRequest, Status: "prepared", Decision: "pending", ExpiresAt: expires}
}

func (s *ExecutionService) requestPersonalAccess(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, emit func(ApprovalView) error) (ExecutionOutcome, error) {
	var out ExecutionOutcome
	if err := s.checkPersonalCall(ctx, actor, conversation, tool, accessRequest); err != nil {
		return out, err
	}
	expires := time.Now().Add(5 * time.Minute)
	_, err := s.db.ExecContext(ctx, `INSERT INTO ai_personal_access_requests(tool_id,session_hash,expires_at) VALUES($1,$2,$3)`, tool, secrets.Hash(token), expires)
	if err != nil {
		return out, err
	}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, _ = s.db.ExecContext(cleanup, "UPDATE ai_personal_access_requests SET decision='cancelled' WHERE tool_id=$1 AND decision='pending'", tool)
	}()
	if emit != nil {
		if err := emit(pickerView(tool, expires)); err != nil {
			return out, err
		}
	}
	ticker := time.NewTicker(300 * time.Millisecond)
	defer ticker.Stop()
	for {
		var decision string
		if err := s.db.QueryRowContext(ctx, "SELECT decision FROM ai_personal_access_requests WHERE tool_id=$1", tool).Scan(&decision); err != nil {
			return out, err
		}
		switch decision {
		case "allowed":
			out.Data = json.RawMessage(`{"granted":true}`)
			return out, nil
		case "denied", "cancelled":
			return out, executionFailure("user_denied", "已取消文件授权")
		}
		if time.Now().After(expires) {
			return out, executionFailure("approval_expired", "文件授权请求已过期")
		}
		select {
		case <-ctx.Done():
			return out, ctx.Err()
		case <-ticker.C:
		}
	}
}

func (s *ExecutionService) pendingPickers(ctx context.Context, actor *auth.User, token string, conversation idgen.ID) ([]ApprovalView, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT r.tool_id,r.expires_at FROM ai_personal_access_requests r JOIN ai_tool_calls tc ON tc.id=r.tool_id JOIN ai_turns t ON t.id=tc.turn_id WHERE t.conversation_id=$1 AND t.user_id=$2 AND r.session_hash=$3 AND r.decision='pending' AND r.expires_at>now() AND tc.status='running' AND t.status='running'`, conversation, actor.ID, secrets.Hash(token))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var views []ApprovalView
	for rows.Next() {
		var tool idgen.ID
		var exp time.Time
		if err := rows.Scan(&tool, &exp); err != nil {
			return nil, err
		}
		views = append(views, pickerView(tool, exp))
	}
	return views, rows.Err()
}

func (s *ExecutionService) DecidePersonalAccess(ctx context.Context, actor *auth.User, token string, conversation, tool idgen.ID, allow bool, items []PersonalSelection) error {
	if _, _, err := s.mode(ctx, actor, token, conversation); err != nil {
		return err
	}
	if err := s.checkPersonalCall(ctx, actor, conversation, tool, accessRequest); err != nil {
		return err
	}
	if len(items) > fileaccess.MaxEntries || allow != (len(items) > 0) {
		return ErrExecution
	}
	// A folder grants only the explicit rows submitted by the browser. Verify
	// each observed version once per directory, without enumerating descendants.
	dirs := map[string]map[string]personalspace.Entry{}
	for _, item := range items {
		if !fileaccess.ValidPersonalPath(item.Path) || item.Path == "/" || item.Version == "" {
			return ErrExecution
		}
		parent := path.Dir(item.Path)
		if dirs[parent] == nil {
			entries, err := s.personalFiles.PersonalDirectory(ctx, actor, parent)
			if err != nil {
				return err
			}
			dirs[parent] = map[string]personalspace.Entry{}
			for _, e := range entries {
				dirs[parent][e.Name] = e
			}
		}
		e, ok := dirs[parent][path.Base(item.Path)]
		if !ok || e.Version != item.Version || e.Directory != item.Directory {
			return executionFailure("selection_changed", "文件已变化，请重新选择")
		}
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	var turn idgen.ID
	if err := tx.QueryRowContext(ctx, "SELECT t.id"+livePersonalCall+" FOR UPDATE OF t,c", tool, conversation, actor.ID, PersonalCopyToolVersion, accessRequest, InlineSessionToolVersion).Scan(&turn); err != nil {
		return ErrExecution
	}
	decision := "denied"
	if allow {
		decision = "allowed"
	}
	res, err := tx.ExecContext(ctx, `UPDATE ai_personal_access_requests SET decision=$3 WHERE tool_id=$1 AND session_hash=$2 AND decision='pending' AND expires_at>now()`, tool, secrets.Hash(token), decision)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil || n != 1 {
		return ErrExecution
	}
	for _, item := range items {
		if _, err := tx.ExecContext(ctx, savePersonalGrant, conversation, item.Path, item.Version, item.Directory); err != nil {
			return err
		}
	}
	if err := s.audit.AuditEventInTx(ctx, tx, actor.Username, "ai.personal_access."+decision, fmt.Sprint(tool), auth.UserAudit(actor.ID, decisionOutcome(decision), fmt.Sprint(len(items)))); err != nil {
		return err
	}
	return tx.Commit()
}

const savePersonalGrant = `INSERT INTO ai_personal_file_grants(conversation_id,path,version,directory) VALUES($1,$2,$3,$4)
ON CONFLICT(conversation_id,path) DO UPDATE SET version=excluded.version,directory=excluded.directory`

func (s *ExecutionService) personalVersion(ctx context.Context, conversation idgen.ID, name string) (string, error) {
	var version string
	err := s.db.QueryRowContext(ctx, "SELECT version FROM ai_personal_file_grants WHERE conversation_id=$1 AND path=$2 AND NOT directory", conversation, name).Scan(&version)
	if errors.Is(err, sql.ErrNoRows) {
		return "", authz.ErrDenied
	}
	return version, err
}

func (s *ExecutionService) openGranted(ctx context.Context, actor *auth.User, conversation idgen.ID, name string) (io.ReadCloser, personalspace.Entry, error) {
	version, err := s.personalVersion(ctx, conversation, name)
	if err != nil {
		return nil, personalspace.Entry{}, err
	}
	body, e, err := s.personalFiles.OpenPersonalVersion(ctx, actor, name, version)
	if err != nil {
		return nil, personalspace.Entry{}, authz.ErrDenied
	}
	if e.Version != version || e.Directory {
		body.Close()
		return nil, personalspace.Entry{}, authz.ErrDenied
	}
	return body, e, nil
}

func (s *ExecutionService) readGranted(ctx context.Context, actor *auth.User, conversation, tool idgen.ID, raw json.RawMessage) (ExecutionOutcome, error) {
	var out ExecutionOutcome
	var args struct {
		Path string `json:"path"`
	}
	if json.Unmarshal(raw, &args) != nil || !fileaccess.ValidPersonalPath(args.Path) {
		return out, ErrExecution
	}
	if err := s.checkPersonalCall(ctx, actor, conversation, tool, "personal_read_file"); err != nil {
		return out, err
	}
	body, e, err := s.openGranted(ctx, actor, conversation, args.Path)
	if err != nil {
		return out, err
	}
	defer body.Close()
	const limit = 32 << 10
	if e.Size > limit {
		return out, executionFailure("file_too_large", "只支持读取 32 KiB 以内的文本文件")
	}
	data, err := io.ReadAll(io.LimitReader(body, limit+1))
	if err != nil || len(data) > limit || int64(len(data)) != int64(e.Size) || !utf8.Valid(data) || strings.IndexByte(string(data), 0) >= 0 {
		return out, executionFailure("invalid_text", "文件已变化或不是文本")
	}
	out.Data, err = json.Marshal(map[string]string{"path": args.Path, "text": string(data)})
	return out, err
}

func (s *ExecutionService) listGranted(ctx context.Context, actor *auth.User, conversation idgen.ID, d fileaccess.CopyDirectory) (ExecutionOutcome, error) {
	var out ExecutionOutcome
	// Read grants first. An unselected guessed path must never probe Owner.
	rows, err := s.db.QueryContext(ctx, `SELECT path,version,directory FROM ai_personal_file_grants WHERE conversation_id=$1 AND
 ((directory AND path=$2) OR (starts_with(path,$3) AND strpos(substr(path,length($3)+1),'/')=0))`, conversation, d.Path, strings.TrimSuffix(d.Path, "/")+"/")
	if err != nil {
		return out, err
	}
	defer rows.Close()
	byPath := map[string]PersonalSelection{}
	for rows.Next() {
		var item PersonalSelection
		if err := rows.Scan(&item.Path, &item.Version, &item.Directory); err != nil {
			return out, err
		}
		byPath[item.Path] = item
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	type entry struct {
		Name      string    `json:"name"`
		Directory bool      `json:"directory"`
		Modified  time.Time `json:"modified"`
	}
	visible := []entry{}
	if d.Path != "/" {
		dir, ok := byPath[d.Path]
		if !ok || !dir.Directory {
			return out, authz.ErrDenied
		}
		entries, err := s.personalFiles.PersonalDirectory(ctx, actor, path.Dir(d.Path))
		if err != nil {
			return out, authz.ErrDenied
		}
		valid := false
		for _, entry := range entries {
			if entry.Directory && entry.Name == path.Base(d.Path) && entry.Version == dir.Version {
				valid = true
				break
			}
		}
		if !valid {
			return out, authz.ErrDenied
		}
	}
	if len(byPath) > 0 {
		live, err := s.personalFiles.PersonalDirectory(ctx, actor, d.Path)
		if err != nil {
			return out, authz.ErrDenied
		}
		for _, e := range live {
			if g, ok := byPath[path.Join(d.Path, e.Name)]; ok && e.Version != "" && g.Version == e.Version && g.Directory == e.Directory {
				visible = append(visible, entry{e.Name, e.Directory, e.Modified})
			}
		}
	}
	sort.Slice(visible, func(i, j int) bool { return visible[i].Name < visible[j].Name })
	start := min(len(visible), d.Offset)
	end := min(len(visible), start+50)
	result := map[string]any{"entries": visible[start:end], "truncated": false}
	if end < len(visible) {
		result["next_offset"] = end
	}
	out.Data, err = json.Marshal(result)
	return out, err
}
