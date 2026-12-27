package sshgate

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/netip"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

type BanChange struct {
	IP        string `json:"ip"`
	Minutes   int    `json:"minutes"`
	Reason    string `json:"reason"`
	ReleaseID string `json:"release_id"`
}

type ProtectionBan struct {
	ID        string     `json:"id"`
	IP        string     `json:"ip"`
	PeerIP    string     `json:"peer_ip,omitempty"`
	Kind      string     `json:"kind"`
	Reason    string     `json:"reason"`
	Actor     string     `json:"actor,omitempty"`
	Hits      int64      `json:"hits"`
	StartedAt time.Time  `json:"started_at"`
	ExpiresAt *time.Time `json:"expires_at,omitempty"`
	EndedAt   *time.Time `json:"ended_at,omitempty"`
	EndReason string     `json:"end_reason,omitempty"`
}

type BanPage struct {
	Total int             `json:"total"`
	Items []ProtectionBan `json:"items"`
}

func readProtection(ctx context.Context, tx *sql.Tx, lock bool) (*sourcePolicy, int64, error) {
	var raw []byte
	var version string
	var generation int64
	q := "SELECT version::text,policy,generation FROM ssh_gateway_protection WHERE singleton"
	if lock {
		q += " FOR UPDATE"
	}
	if err := tx.QueryRowContext(ctx, q).Scan(&version, &raw, &generation); err != nil {
		return nil, 0, err
	}
	var c ProtectionConfig
	if err := json.Unmarshal(raw, &c); err != nil {
		return nil, 0, err
	}
	c.Version = version
	p, err := compileProtection(c)
	return p, generation, err
}

// Refresh another Panel's changes as part of the normal listener reconcile.
// Never use a partially loaded policy to attribute a new connection.
func (s *Service) loadProtection(ctx context.Context) error {
	g := &s.protection
	g.writes.Lock()
	defer g.writes.Unlock()
	var generation int64
	if err := s.db.QueryRowContext(ctx, "SELECT generation FROM ssh_gateway_protection WHERE singleton").Scan(&generation); err != nil {
		return err
	}
	if g.generation == generation && g.policy != nil {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return err
	}
	defer tx.Rollback()
	p, generation, err := readProtection(ctx, tx, false)
	if err != nil {
		return err
	}
	active, err := readActiveBans(ctx, tx)
	if err != nil {
		return err
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.publish(p, generation, active, nil)
	return nil
}

func readActiveBans(ctx context.Context, tx *sql.Tx) (map[netip.Addr]activeBan, error) {
	active := make(map[netip.Addr]activeBan)
	rows, err := tx.QueryContext(ctx, `SELECT id::text,host(ip),kind='observed',expires_at FROM ssh_gateway_bans WHERE ended_at IS NULL`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var b activeBan
		var ip string
		var until sql.NullTime
		if err := rows.Scan(&b.id, &ip, &b.observed, &until); err != nil {
			return nil, err
		}
		addr, err := parseSourceIP(ip)
		if err != nil {
			return nil, err
		}
		b.until = until.Time
		active[addr] = b
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return active, nil
}

// Called with both locks held. Publish policy and bans together, either from
// the same snapshot or by applying changes to its immediate predecessor.
func (g *loginProtection) publish(p *sourcePolicy, generation int64, snapshot, changes map[netip.Addr]activeBan) {
	if g.pending == nil {
		g.pending = make(map[netip.Addr]int)
	}
	if g.hits == nil {
		g.hits = make(map[string]int64)
	}
	if g.policy == nil || g.policy.Version != p.Version {
		g.policy = p
		g.failures = make(map[netip.Addr][]time.Time)
	}
	g.generation = generation
	now := time.Now()
	if snapshot != nil {
		g.active = snapshot
		for ip, b := range snapshot {
			if b.active(now) {
				delete(g.failures, ip)
			}
		}
		return
	}
	for ip, b := range changes {
		if b.id == "" {
			// Failures may already be accumulating again after expiry.
			// Preserve that window when the cleanup worker retires the row.
			if g.active[ip].active(now) {
				delete(g.failures, ip)
			}
			delete(g.active, ip)
		} else {
			g.active[ip] = b
			delete(g.failures, ip)
		}
	}
}

func (s *Service) Protection(ctx context.Context, actor *auth.User) (ProtectionConfig, error) {
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return ProtectionConfig{}, err
	}
	defer tx.Rollback()
	p, _, err := readProtection(ctx, tx, false)
	if err != nil {
		return ProtectionConfig{}, err
	}
	return p.ProtectionConfig, nil
}

const banColumns = `id::text,host(ip),coalesce(host(peer_ip),''),kind,reason,actor,hits,started_at,expires_at,ended_at,coalesce(end_reason,'')`

type rowScanner interface{ Scan(...any) error }

func scanBan(row rowScanner) (ProtectionBan, error) {
	var b ProtectionBan
	err := row.Scan(&b.ID, &b.IP, &b.PeerIP, &b.Kind, &b.Reason, &b.Actor, &b.Hits, &b.StartedAt, &b.ExpiresAt, &b.EndedAt, &b.EndReason)
	return b, err
}

func (s *Service) ProtectionBans(ctx context.Context, actor *auth.User, history bool, page, size int) (BanPage, error) {
	out := BanPage{Items: []ProtectionBan{}}
	if page < 1 || size < 1 || size > 100 || page > math.MaxInt/size {
		return out, ErrInvalid
	}
	g := &s.protection
	g.writes.Lock()
	defer g.writes.Unlock()
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return out, err
	}
	defer tx.Rollback()
	// Take a consistent page even when another instance expires a ban.
	if _, err = tx.ExecContext(ctx, "SELECT generation FROM ssh_gateway_protection WHERE singleton FOR SHARE"); err != nil {
		return out, err
	}
	where, order := "ended_at IS NULL", "started_at DESC,id"
	if history {
		where, order = "ended_at IS NOT NULL", "ended_at DESC,id"
	}
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM ssh_gateway_bans WHERE "+where).Scan(&out.Total); err != nil {
		return out, err
	}
	rows, err := tx.QueryContext(ctx, "SELECT "+banColumns+" FROM ssh_gateway_bans WHERE "+where+" ORDER BY "+order+" LIMIT $1 OFFSET $2", size, (page-1)*size)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		b, err := scanBan(rows)
		if err != nil {
			return out, err
		}
		g.mu.Lock()
		b.Hits += g.hits[b.ID]
		g.mu.Unlock()
		out.Items = append(out.Items, b)
	}
	return out, rows.Err()
}

func (s *Service) SaveProtection(ctx context.Context, actor *auth.User, session string, cfg ProtectionConfig, ticket string) (ProtectionConfig, error) {
	p, err := compileProtection(cfg)
	if err != nil {
		return ProtectionConfig{}, err
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		return ProtectionConfig{}, err
	}
	err = s.changeProtection(ctx, actor, func(m *banMutation) error {
		if cfg.Version != m.policy.Version {
			return ErrConflict
		}
		if err := s.auth.VerifySessionTicket(ctx, m.tx, actor.ID, session, auth.SSHProtectionScope(session, string(raw)), ticket); err != nil {
			return err
		}
		saved := p.ProtectionConfig
		saved.Version = ""
		data, err := json.Marshal(saved)
		if err != nil {
			return err
		}
		if err = m.tx.QueryRowContext(ctx, `UPDATE ssh_gateway_protection SET version=gen_random_uuid(),policy=$1::jsonb WHERE singleton RETURNING version::text`, string(data)).Scan(&p.Version); err != nil {
			return err
		}
		// Never carry hypothetical blocks into enforcement. Exemptions affect
		// automatic decisions only, including those already in effect.
		if err = m.endByPolicy(p); err != nil {
			return err
		}
		m.policy = p
		detail := auth.UserAudit(actor.ID, "succeeded", string(data))
		detail.ResourceType, detail.ResourceName = "system_setting", "SSH"
		return s.auth.AuditEventInTx(ctx, m.tx, actor.Username, "ssh_gateway.protection.update", "ssh", detail)
	})
	if err != nil {
		return ProtectionConfig{}, err
	}
	return p.ProtectionConfig, nil
}

func (s *Service) ChangeBan(ctx context.Context, actor *auth.User, session string, c BanChange, ticket string) error {
	ip, err := parseSourceIP(c.IP)
	if err != nil || c.Minutes < 0 || c.Minutes > 525600 || utf8.RuneCountInString(c.Reason) > 160 || strings.IndexFunc(c.Reason, unicode.IsControl) >= 0 {
		return ErrInvalid
	}
	release := c.ReleaseID != ""
	if release && (uuid.Validate(c.ReleaseID) != nil || c.Minutes != 0 || c.Reason != "") {
		return ErrInvalid
	}
	raw, err := json.Marshal(c)
	if err != nil {
		return err
	}
	return s.changeProtection(ctx, actor, func(m *banMutation) error {
		current, err := m.current(ip)
		if err != nil {
			return err
		}
		if release && (current.ID == "" || current.ID != c.ReleaseID) {
			return ErrConflict
		}
		if err := s.auth.VerifySessionTicket(ctx, m.tx, actor.ID, session, auth.SSHBanScope(session, string(raw), release), ticket); err != nil {
			return err
		}
		if release {
			return m.end(current, "released", actor)
		}
		if current.ID != "" {
			if current.Kind != "observed" {
				return ErrConflict
			}
			if err = m.end(current, "policy", nil); err != nil {
				return err
			}
		}
		b := ProtectionBan{IP: ip.String(), Kind: "manual", Reason: strings.TrimSpace(c.Reason), Actor: actor.Username}
		if c.Minutes > 0 {
			until := m.now.Add(time.Duration(c.Minutes) * time.Minute)
			b.ExpiresAt = &until
		}
		return m.create(b, actor)
	})
}

// The singleton row serializes transitions across Panel processes. Within
// one process, publish committed deltas without rescanning every blocked IP.
type banMutation struct {
	ctx     context.Context
	tx      *sql.Tx
	auth    *auth.Service
	policy  *sourcePolicy
	now     time.Time
	changed map[netip.Addr]activeBan
	flushed map[string]int64
}

func (s *Service) changeProtection(ctx context.Context, actor *auth.User, fn func(*banMutation) error) error {
	g := &s.protection
	g.writes.Lock()
	defer g.writes.Unlock()
	tx, err := s.access.AdminTransaction(ctx, actor)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return s.transition(ctx, tx, fn)
}

func (s *Service) transition(ctx context.Context, tx *sql.Tx, fn func(*banMutation) error) error {
	g := &s.protection
	p, generation, err := readProtection(ctx, tx, true)
	if err != nil {
		return err
	}
	m := &banMutation{ctx: ctx, tx: tx, auth: s.auth, policy: p, now: time.Now(), changed: make(map[netip.Addr]activeBan)}
	g.mu.Lock()
	m.flushed = g.hits
	g.hits = make(map[string]int64)
	g.mu.Unlock()
	committed := false
	defer func() {
		if !committed {
			g.mu.Lock()
			for id, n := range m.flushed {
				g.hits[id] += n
			}
			g.mu.Unlock()
		}
	}()
	if len(m.flushed) > 0 {
		ids := make([]string, 0, len(m.flushed))
		counts := make([]int64, 0, len(m.flushed))
		for id, n := range m.flushed {
			ids = append(ids, id)
			counts = append(counts, n)
		}
		if _, err = tx.ExecContext(ctx, `UPDATE ssh_gateway_bans b SET hits=b.hits+delta.n
 FROM unnest($1::text[], $2::bigint[]) AS delta(id,n) WHERE b.id=delta.id::uuid`, ids, counts); err != nil {
			return err
		}
	}
	if err = fn(m); err != nil {
		return err
	}
	changed := len(m.changed) > 0 || p.Version != m.policy.Version
	if changed {
		if _, err = tx.ExecContext(ctx, "UPDATE ssh_gateway_protection SET generation=generation+1 WHERE singleton"); err != nil {
			return err
		}
	}
	var snapshot map[netip.Addr]activeBan
	if g.generation != generation || g.policy == nil {
		// Another Panel committed between reconciliations. Our delta
		// alone cannot describe its changes.
		snapshot, err = readActiveBans(ctx, tx)
		if err != nil {
			return err
		}
	}
	if err = tx.Commit(); err != nil {
		return err
	}
	committed = true
	if changed {
		generation++
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.publish(m.policy, generation, snapshot, m.changed)
	return nil
}

func (m *banMutation) current(ip netip.Addr) (ProtectionBan, error) {
	b, err := scanBan(m.tx.QueryRowContext(m.ctx, "SELECT "+banColumns+" FROM ssh_gateway_bans WHERE ip=$1 AND ended_at IS NULL", ip.String()))
	if errors.Is(err, sql.ErrNoRows) {
		return ProtectionBan{}, nil
	}
	if err == nil && b.ExpiresAt != nil && !m.now.Before(*b.ExpiresAt) {
		return ProtectionBan{}, m.end(b, "expired", nil)
	}
	return b, err
}

func (m *banMutation) create(b ProtectionBan, actor *auth.User) error {
	if err := m.tx.QueryRowContext(m.ctx, `INSERT INTO ssh_gateway_bans(ip,peer_ip,kind,reason,actor,started_at,expires_at)
    VALUES($1,nullif($2,'')::inet,$3,$4,$5,$6,$7) RETURNING id::text`, b.IP, b.PeerIP, b.Kind, b.Reason, b.Actor, m.now, b.ExpiresAt).Scan(&b.ID); err != nil {
		return err
	}
	a := activeBan{id: b.ID, observed: b.Kind == "observed"}
	if b.ExpiresAt != nil {
		a.until = *b.ExpiresAt
	}
	m.changed[netip.MustParseAddr(b.IP)] = a
	action := b.Kind
	if actor != nil {
		action = "create"
	}
	return m.audit(b, action, actor)
}

func (m *banMutation) end(b ProtectionBan, why string, actor *auth.User) error {
	endedAt := m.now
	if why == "expired" && b.ExpiresAt != nil {
		// Enforcement ends at the deadline even when the Panel was offline.
		endedAt = *b.ExpiresAt
	}
	if _, err := m.tx.ExecContext(m.ctx, "UPDATE ssh_gateway_bans SET ended_at=$1,end_reason=$2 WHERE id=$3 AND ended_at IS NULL", endedAt, why, b.ID); err != nil {
		return err
	}
	m.changed[netip.MustParseAddr(b.IP)] = activeBan{}
	b.EndReason = why
	action := "release"
	if why == "expired" {
		action = "expired"
	}
	return m.audit(b, action, actor)
}

func (m *banMutation) audit(b ProtectionBan, action string, actor *auth.User) error {
	name := "system"
	d := auth.AuditDetail{ActorType: "system", Outcome: "succeeded", ResourceType: "gateway", ResourceName: b.IP, ExpiresAt: b.ExpiresAt}
	if actor != nil {
		name = actor.Username
		d.ActorType = "user"
		d.ActorID = actor.ID
	}
	d.Context = fmt.Sprintf("source=%s kind=%s hits=%d", b.IP, b.Kind, b.Hits)
	if b.PeerIP != "" {
		d.Context += " tcp_peer=" + b.PeerIP
	}
	if b.EndReason != "" {
		d.Context += " end=" + b.EndReason
	}
	if b.Kind != "manual" {
		d.Context += " reason=" + b.Reason
	}
	return m.auth.AuditEventInTx(m.ctx, m.tx, name, "ssh_gateway.ban."+action, b.ID, d)
}

func (m *banMutation) endMatching(where string, args ...any) error {
	rows, err := m.tx.QueryContext(m.ctx, "SELECT "+banColumns+" FROM ssh_gateway_bans WHERE ended_at IS NULL AND "+where, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	var ending []ProtectionBan
	for rows.Next() {
		b, err := scanBan(rows)
		if err != nil {
			return err
		}
		ending = append(ending, b)
	}
	if err = rows.Err(); err != nil {
		return err
	}
	for _, b := range ending {
		why := "policy"
		if b.ExpiresAt != nil && !m.now.Before(*b.ExpiresAt) {
			why = "expired"
		}
		if err = m.end(b, why, nil); err != nil {
			return err
		}
	}
	return nil
}

func (m *banMutation) endByPolicy(p *sourcePolicy) error {
	if p.Mode != m.policy.Mode {
		return m.endMatching("kind<>'manual'")
	}
	if len(p.exempt) == 0 {
		return nil
	}
	ranges := make([]string, 0, len(p.exempt))
	for _, prefix := range p.exempt {
		ranges = append(ranges, prefix.String())
	}
	return m.endMatching("kind<>'manual' AND ip <<= ANY ($1::inet[])", ranges)
}

// Called with writes held. Counts for observation are kept separate so that
// a newly enabled enforcement policy starts with a clean escalation ladder.
func (s *Service) autoBan(ctx context.Context, p *sourcePolicy, ip, peer netip.Addr, reason string) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return s.transition(ctx, tx, func(m *banMutation) error {
		if m.policy.Version != p.Version {
			return nil
		}
		current, err := m.current(ip)
		if err != nil || current.ID != "" {
			return err
		}
		kind := "automatic"
		if p.Mode == "observe" {
			kind = "observed"
		}
		var prior int
		if err = m.tx.QueryRowContext(ctx, `SELECT count(*) FROM ssh_gateway_bans WHERE ip=$1 AND kind=$2 AND started_at>=$3`, ip.String(), kind, m.now.Add(-time.Duration(p.RepeatDays)*24*time.Hour)).Scan(&prior); err != nil {
			return err
		}
		until := m.now.Add(p.duration(prior))
		return m.create(ProtectionBan{IP: ip.String(), PeerIP: peer.String(), Kind: kind, Reason: reason, ExpiresAt: &until}, nil)
	})
}

func (s *Service) maintainBans(ctx context.Context) error {
	g := &s.protection
	g.writes.Lock()
	defer g.writes.Unlock()
	g.mu.Lock()
	due := len(g.hits) > 0
	if !due {
		now := time.Now()
		for _, b := range g.active {
			if !b.active(now) {
				due = true
				break
			}
		}
	}
	g.mu.Unlock()
	if !due {
		return nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return s.transition(ctx, tx, func(m *banMutation) error { return m.endMatching("expires_at <= $1", m.now) })
}
