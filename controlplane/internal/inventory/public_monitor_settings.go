package inventory

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type MonitorSelection struct {
	HostID idgen.ID `json:"host_id"`
	Name   string   `json:"name"`
}

type monitorCandidate struct {
	ID   idgen.ID `json:"id"`
	Name string   `json:"name"`
	Icon string   `json:"icon"`
}

type MonitorSettings struct {
	Enabled    bool               `json:"enabled"`
	Version    idgen.Long         `json:"version"`
	Wallpapers map[string]string  `json:"wallpapers"`
	Selected   []MonitorSelection `json:"selected"`
	Candidates []monitorCandidate `json:"candidates"`
}

func (s *Store) MonitorSettings(ctx context.Context, actor *auth.User) (MonitorSettings, error) {
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return MonitorSettings{}, err
	}
	defer tx.Rollback()
	return readMonitorSettings(ctx, tx)
}

func readMonitorSettings(ctx context.Context, tx *sql.Tx) (MonitorSettings, error) {
	out := MonitorSettings{Selected: []MonitorSelection{}, Candidates: []monitorCandidate{}}
	err := tx.QueryRowContext(ctx, "SELECT enabled,version FROM public_monitor_settings WHERE singleton FOR SHARE").Scan(&out.Enabled, &out.Version)
	if err != nil {
		return out, err
	}
	out.Wallpapers, err = readMonitorWallpapers(ctx, tx)
	if err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT h.id,h.name,h.icon_key,n.public_name
		FROM hosts h LEFT JOIN public_monitor_nodes n ON n.host_id=h.id
		WHERE h.removed_at IS NULL ORDER BY n.position NULLS LAST,h.name,h.id`)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var asset monitorCandidate
		var name *string
		if err := rows.Scan(&asset.ID, &asset.Name, &asset.Icon, &name); err != nil {
			return out, err
		}
		out.Candidates = append(out.Candidates, asset)
		if name != nil {
			out.Selected = append(out.Selected, MonitorSelection{HostID: asset.ID, Name: *name})
		}
	}
	return out, rows.Err()
}

type MonitorUpdate struct {
	Enabled    *bool              `json:"enabled"`
	Version    *idgen.Long        `json:"version"`
	Selected   []MonitorSelection `json:"selected"`
	Wallpapers map[string]string  `json:"wallpapers"`
}

func (s *Store) SaveMonitorSettings(ctx context.Context, actor *auth.User, input MonitorUpdate, files map[string][]byte) (MonitorSettings, error) {
	if input.Enabled == nil || input.Version == nil || input.Selected == nil {
		return MonitorSettings{}, ErrInvalid
	}
	seen := make(map[idgen.ID]bool, len(input.Selected))
	for i := range input.Selected {
		entry := &input.Selected[i]
		entry.Name = strings.TrimSpace(entry.Name)
		if entry.HostID <= 0 || seen[entry.HostID] || entry.Name == "" || utf8.RuneCountInString(entry.Name) > 128 || strings.IndexFunc(entry.Name, unicode.IsControl) >= 0 {
			return MonitorSettings{}, ErrInvalid
		}
		seen[entry.HostID] = true
	}
	if len(input.Wallpapers) != 2 {
		return MonitorSettings{}, ErrInvalid
	}
	type image struct {
		mediaType string
		data      []byte
	}
	images := make(map[string]image)
	for _, slot := range []string{"desktop", "mobile"} {
		switch input.Wallpapers[slot] {
		case "replace":
			kind, data, err := auth.NormalizeWallpaper(ctx, files[slot])
			if err != nil {
				return MonitorSettings{}, err
			}
			images[slot] = image{kind, data}
		case "keep", "remove":
			if _, ok := files[slot]; ok {
				return MonitorSettings{}, ErrInvalid
			}
		default:
			return MonitorSettings{}, ErrInvalid
		}
	}
	// Membership reloads and settings writes acquire the writer and DB in
	// the same order. Readers keep serving the last complete publication.
	s.live.mu.Lock()
	defer s.live.mu.Unlock()
	recent := s.recentMetrics()
	tx, err := s.adminTx(ctx, actor)
	if err != nil {
		return MonitorSettings{}, err
	}
	defer tx.Rollback()
	var revision idgen.Long
	err = tx.QueryRowContext(ctx, `UPDATE public_monitor_settings SET enabled=$1,version=version+1
		WHERE singleton AND version=$2 RETURNING version`, *input.Enabled, *input.Version).Scan(&revision)
	if errors.Is(err, sql.ErrNoRows) {
		return MonitorSettings{}, ErrConflict
	}
	if err != nil {
		return MonitorSettings{}, err
	}
	for slot, action := range input.Wallpapers {
		switch action {
		case "remove":
			_, err = tx.ExecContext(ctx, "DELETE FROM public_monitor_wallpapers WHERE slot=$1", slot)
		case "replace":
			img := images[slot]
			_, err = tx.ExecContext(ctx, `INSERT INTO public_monitor_wallpapers(slot,media_id,media_type,content)
				VALUES($1,$2,$3,$4) ON CONFLICT(slot) DO UPDATE SET media_id=EXCLUDED.media_id,
				media_type=EXCLUDED.media_type,content=EXCLUDED.content`, slot, uuid.NewString(), img.mediaType, img.data)
		}
		if err != nil {
			return MonitorSettings{}, err
		}
	}
	selected, err := json.Marshal(input.Selected)
	if err != nil {
		return MonitorSettings{}, err
	}
	// Retained selections keep their links across edits and reordering. A new
	// publication after removal gets a different random key.
	result, err := tx.ExecContext(ctx, `INSERT INTO public_monitor_nodes(host_id,public_name,position,public_key)
		SELECT h.id,entry->>'name',idx-1,replace(gen_random_uuid()::text,'-','')
		FROM jsonb_array_elements($1::jsonb) WITH ORDINALITY AS selected(entry,idx)
		JOIN hosts h ON h.id=(entry->>'host_id')::bigint AND h.removed_at IS NULL
		ON CONFLICT(host_id) DO UPDATE SET public_name=EXCLUDED.public_name,position=EXCLUDED.position`, string(selected))
	if err != nil {
		return MonitorSettings{}, err
	}
	count, err := result.RowsAffected()
	if err != nil {
		return MonitorSettings{}, err
	}
	if int(count) != len(input.Selected) {
		return MonitorSettings{}, ErrInvalid
	}
	if _, err = tx.ExecContext(ctx, `DELETE FROM public_monitor_nodes WHERE host_id NOT IN (
		SELECT (entry->>'host_id')::bigint FROM jsonb_array_elements($1::jsonb) entry)`, string(selected)); err != nil {
		return MonitorSettings{}, err
	}
	detail := auth.AuditDetail{ActorType: "user", ActorID: actor.ID, Outcome: "succeeded", ResourceType: "system_setting", ResourceName: "公开监控页", Revision: revision}
	if err = s.audit.AuditEventInTx(ctx, tx, actor.Username, "system.setting.update", "public_monitor", detail); err != nil {
		return MonitorSettings{}, err
	}
	out, err := readMonitorSettings(ctx, tx)
	if err != nil {
		return MonitorSettings{}, err
	}
	// Publish only committed state. Admissions racing this save see either the
	// previous complete publication or the new one, never a mixed selection.
	next := new(liveMonitor)
	if err = next.load(ctx, tx); err != nil {
		return MonitorSettings{}, err
	}
	if err = tx.Commit(); err != nil {
		s.live.reset()
		return MonitorSettings{}, err
	}
	s.live.install(next)
	s.live.overlay(recent)
	s.live.publish()
	return out, nil
}

func readMonitorWallpapers(ctx context.Context, tx *sql.Tx) (map[string]string, error) {
	rows, err := tx.QueryContext(ctx, "SELECT slot, media_id FROM public_monitor_wallpapers")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string]string)
	for rows.Next() {
		var slot, id string
		if err := rows.Scan(&slot, &id); err != nil {
			return nil, err
		}
		result[slot] = id
	}
	return result, rows.Err()
}

func (s *Store) MonitorWallpaper(ctx context.Context, id string, public bool) (string, []byte, error) {
	var mediaType string
	var data []byte
	err := s.db.QueryRowContext(ctx, `SELECT w.media_type,w.content FROM public_monitor_wallpapers w, public_monitor_settings s
		WHERE s.singleton AND (s.enabled OR NOT $2) AND w.media_id=$1`, id, public).Scan(&mediaType, &data)
	return mediaType, data, err
}
