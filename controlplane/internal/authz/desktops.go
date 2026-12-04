package authz

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type DesktopConnection struct {
	ID       idgen.ID `json:"id"`
	Protocol string   `json:"protocol"`
	Name     string   `json:"name"`
	Address  string   `json:"address"`
	Port     int      `json:"port"`
	Username string   `json:"username,omitempty"`
}

func desktopProtocol(action Action) string {
	switch action {
	case RDPDesktop:
		return "rdp"
	case VNCDesktop:
		return "vnc"
	default:
		return ""
	}
}

func (s *Service) NewDesktopID() idgen.ID { return s.ids.NewID() }

func desktopName(name, fallback string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		name = fallback
	}
	if len(name) > 128 || !utf8.ValidString(name) || strings.ContainsAny(name, "\x00\r\n") {
		return "", ErrInvalid
	}
	return name, nil
}

func (s *Service) CanUseDesktop(ctx context.Context, user *auth.User, host, connection idgen.ID, action Action) (bool, error) {
	return canUseDesktop(ctx, s.db, user, host, connection, action)
}

func canUseDesktop(ctx context.Context, q rowQuerier, user *auth.User, host, connection idgen.ID, action Action) (bool, error) {
	kind := desktopProtocol(action)
	if kind == "" || user == nil || user.ID <= 0 || host <= 0 || connection <= 0 {
		return false, nil
	}
	var allowed bool
	err := q.QueryRowContext(ctx, `SELECT EXISTS (
SELECT 1 FROM users u JOIN hosts h ON h.id=$2 JOIN `+kind+`_desktops d ON d.host_id=h.id
WHERE u.id=$1 AND u.enabled AND h.removed_at IS NULL AND d.id=$3
AND (u.role='admin' OR EXISTS (SELECT 1 FROM `+kind+`_connection_grants g
WHERE g.user_id=u.id AND g.host_id=d.host_id AND g.connection_id=d.id)))`, user.ID, host, connection).Scan(&allowed)
	return allowed, err
}

func (s *Service) DesktopConnections(ctx context.Context, user *auth.User, host idgen.ID) ([]DesktopConnection, error) {
	visible, err := s.CanAccessHost(ctx, user, host)
	if err != nil {
		return nil, err
	}
	if !visible {
		return nil, ErrDenied
	}
	rows, err := s.db.QueryContext(ctx, `WITH actor AS (SELECT id,role FROM users WHERE id=$1 AND enabled)
SELECT 'rdp',d.id,d.name,d.address,d.port,d.username FROM rdp_desktops d JOIN hosts h ON h.id=d.host_id CROSS JOIN actor u
WHERE d.host_id=$2 AND h.removed_at IS NULL AND (u.role='admin' OR EXISTS (
    SELECT 1 FROM rdp_connection_grants g WHERE g.user_id=u.id AND g.connection_id=d.id
))
UNION ALL
SELECT 'vnc',d.id,d.name,d.address,d.port,'' FROM vnc_desktops d JOIN hosts h ON h.id=d.host_id CROSS JOIN actor u
WHERE d.host_id=$2 AND h.removed_at IS NULL AND (u.role='admin' OR EXISTS (
    SELECT 1 FROM vnc_connection_grants g WHERE g.user_id=u.id AND g.connection_id=d.id
))
ORDER BY 1,3,2`, user.ID, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DesktopConnection{}
	for rows.Next() {
		var item DesktopConnection
		if err := rows.Scan(&item.Protocol, &item.ID, &item.Name, &item.Address, &item.Port, &item.Username); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func readDesktopGrantIDs(ctx context.Context, tx *sql.Tx, user, host idgen.ID, kind string) ([]idgen.ID, error) {
	rows, err := tx.QueryContext(ctx, `SELECT connection_id FROM `+kind+`_connection_grants WHERE user_id=$1 AND host_id=$2 ORDER BY connection_id`, user, host)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	ids := []idgen.ID{}
	for rows.Next() {
		var id idgen.ID
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func desktopGrantIDs(kind string) string {
	return `COALESCE((SELECT json_agg(d.connection_id ORDER BY d.connection_id)
FROM ` + kind + `_connection_grants d WHERE d.user_id=g.user_id AND d.host_id=g.host_id), '[]'::json)`
}

func resolveDesktopGrants(ctx context.Context, tx *sql.Tx, user idgen.ID, g *Grant) error {
	for _, entry := range []struct {
		protocol string
		legacy   *bool
		ids      *[]idgen.ID
	}{
		{"vnc", &g.VNCDesktop, &g.VNCConnectionIDs},
		{"rdp", &g.RDPDesktop, &g.RDPConnectionIDs},
	} {
		explicit := *entry.ids != nil
		if !explicit {
			ids, err := readDesktopGrantIDs(ctx, tx, user, g.HostID, entry.protocol)
			if err != nil {
				return err
			}
			ids = slices.DeleteFunc(ids, func(id idgen.ID) bool { return id == g.HostID })
			if *entry.legacy {
				var exists bool
				if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM `+entry.protocol+`_desktops WHERE host_id=$1 AND id=$1)`, g.HostID).Scan(&exists); err != nil {
					return err
				}
				if exists {
					ids = append(ids, g.HostID)
				}
			}
			*entry.ids = ids
		}
		if explicit {
			*entry.legacy = slices.Contains(*entry.ids, g.HostID)
		}
	}
	return nil
}

func writeDesktopGrants(ctx context.Context, tx *sql.Tx, user idgen.ID, g Grant) error {
	for _, entry := range []struct {
		protocol string
		ids      []idgen.ID
	}{{"vnc", g.VNCConnectionIDs}, {"rdp", g.RDPConnectionIDs}} {
		if _, err := tx.ExecContext(ctx, `DELETE FROM `+entry.protocol+`_connection_grants WHERE user_id=$1 AND host_id=$2`, user, g.HostID); err != nil {
			return err
		}
		if err := insertConnectionGrants(ctx, tx, user, g.HostID, entry.protocol, entry.ids); err != nil {
			return err
		}
	}
	return nil
}

func desktopID(host idgen.ID, selection []idgen.ID) idgen.ID {
	if len(selection) != 0 {
		return selection[0]
	}
	return host
}

func syncLegacyDesktopGrant(ctx context.Context, tx *sql.Tx, kind string, host idgen.ID, removed bool) error {
	if removed {
		_, err := tx.ExecContext(ctx, "UPDATE host_grants SET "+kind+"_desktop=false WHERE host_id=$1", host)
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO `+kind+`_connection_grants (user_id, host_id, connection_id)
SELECT user_id, host_id, host_id FROM host_grants WHERE host_id=$1 AND `+kind+`_desktop ON CONFLICT DO NOTHING`, host)
	return err
}
