package sshgate

import (
	"encoding/json"
	"errors"
	"net/netip"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/naluoxi/opscairn/controlplane"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/store"
)

func TestSSHProtectionWindows(t *testing.T) {
	c := ProtectionConfig{Mode: "enforce", WindowMinutes: 10, MaxFailures: 3, BanMinutes: 15, MaxBanMinutes: 1440, RepeatDays: 7, MaxPending: 2, TrustedProxies: []string{"192.0.2.1/32", "2001:db8:1::/48"}, ProxyEnabled: true, Exemptions: []string{"192.0.2.0/24"}}
	p, err := compileProtection(c)
	if err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{
		"", "*", "::/0", "0.0.0.0/0", "192.0.2.1/24", "::ffff:192.0.2.1/128", "fe80::1%en0",
		"::ffff:192.0.2.1%en0", "127.1", "example.org", "224.1.2.3", "::", "192.0.2.1/35", "255.255.255.255/32",
	} {
		c.TrustedProxies = []string{bad}
		if _, err := compileProtection(c); !errors.Is(err, ErrInvalid) {
			t.Fatalf("accepted %q", bad)
		}
	}
	for _, tt := range []struct {
		n    int
		want time.Duration
	}{{0, 15 * time.Minute}, {1, 30 * time.Minute}, {6, 16 * time.Hour}, {7, 24 * time.Hour}, {10000, 24 * time.Hour}} {
		if d := p.duration(tt.n); d != tt.want {
			t.Errorf("duration(%d) = %v", tt.n, d)
		}
	}
	var s Service
	g := &s.protection
	g.policy = p
	g.failures = map[netip.Addr][]time.Time{}
	g.pending = map[netip.Addr]int{}
	ip := netip.MustParseAddr("2001:db8:2::1")
	if enabled, trusted, ready := s.proxyPolicy(netip.MustParseAddr("::ffff:192.0.2.1")); !enabled || !trusted || !ready {
		t.Fatal("IPv4-mapped proxy")
	}
	if _, trusted, _ := s.proxyPolicy(netip.MustParseAddr("192.0.2.11")); trusted {
		t.Fatal("exemption incorrectly trusted as proxy")
	}
	now := time.Now()
	for i := 0; i < 5; i++ {
		g.failed(netip.MustParseAddr("192.0.2.11"), now)
	}
	if len(g.failures) != 0 {
		t.Fatal("exempt address counted")
	}
	for i, m := range []int{0, 9, 10, 11} {
		if got := g.failed(ip, now.Add(time.Duration(m)*time.Minute)); (got != nil) != (i == 3) {
			t.Fatalf("rolling window at %d", m)
		}
	}
	for i := 0; i < 2; i++ {
		release, ok := s.admitSSH(ip)
		if !ok {
			t.Fatal("early concurrency limit")
		}
		defer release()
	}
	if _, ok := s.admitSSH(ip); ok {
		t.Fatal("missing pending limit")
	}
	release, ok := s.admitSSH(netip.MustParseAddr("192.0.2.2"))
	if !ok {
		t.Fatal("pending limit shared across clients")
	}
	release()
}

// Each integration test owns a disposable schema and uses real session
// verification when changing policy, including after recreating the service.
func protectionFixture(t *testing.T) (*Service, *auth.User, func(ProtectionConfig) ProtectionConfig) {
	t.Helper()
	dsn := os.Getenv("OPSCAIRN_TEST_DSN")
	if dsn == "" {
		t.Skip("requires OPSCAIRN_TEST_DSN")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid test DSN")
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { admin.Close() })
	name := "ssh_protection_" + strings.ReplaceAll(uuid.NewString(), "-", "")
	if _, err = admin.Exec("CREATE SCHEMA " + name); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if _, err := admin.Exec("DROP SCHEMA " + name + " CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = name
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	ctx := t.Context()
	if _, err = store.Migrate(ctx, db, controlplane.MigrationsFS, store.MigrateOptions{}); err != nil {
		t.Fatal(err)
	}
	ids, err := idgen.New(317)
	if err != nil {
		t.Fatal(err)
	}
	accounts := auth.NewService(db, time.Hour, 4, ids)
	s := New(db, ids, accounts, authz.NewService(db, accounts, ids))
	user, pwd, err := accounts.CreateUserWithRole(ctx, "owner", "admin")
	if err != nil {
		t.Fatal(err)
	}
	_, session, err := accounts.Authenticate(ctx, user.Username, pwd)
	if err != nil {
		t.Fatal(err)
	}
	if err = s.loadProtection(ctx); err != nil {
		t.Fatal(err)
	}
	save := func(c ProtectionConfig) ProtectionConfig {
		t.Helper()
		b, _ := json.Marshal(c)
		ticket, err := accounts.VerifyStepUp(ctx, user.ID, session, auth.SSHProtectionScope(session, string(b)), auth.Reauthentication{Password: pwd})
		if err != nil {
			t.Fatal(err)
		}
		c, err = s.SaveProtection(ctx, user, session, c, ticket)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}
	return s, user, save
}

func TestSSHProtectionConcurrentRestartAndExpiry(t *testing.T) {
	s, admin, save := protectionFixture(t)
	ctx := t.Context()
	c, err := s.Protection(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	c.Mode = "enforce"
	c = save(c)
	ip := netip.MustParseAddr("2001:db8:abcd::1")
	peer := netip.MustParseAddr("192.0.2.1")
	var w sync.WaitGroup
	for range 48 {
		w.Go(func() { s.recordSSHFailure(ctx, ip, peer, "otp") })
	}
	w.Wait()
	one := func(s *Service, history bool) ProtectionBan {
		t.Helper()
		page, err := s.ProtectionBans(ctx, admin, history, 1, 20)
		if err != nil || page.Total != 1 || len(page.Items) != 1 {
			t.Fatalf("history=%v %+v err=%v", history, page, err)
		}
		return page.Items[0]
	}
	first := one(s, false)
	if first.Kind != "automatic" || first.PeerIP != peer.String() || first.ExpiresAt.Sub(first.StartedAt) != 15*time.Minute {
		t.Fatalf("invalid first ban: %+v", first)
	}
	another := New(s.db, s.ids, s.auth, s.access)
	if err = another.loadProtection(ctx); err != nil {
		t.Fatal(err)
	}
	for range 1000 {
		if _, ok := another.admitSSH(ip); ok {
			t.Fatal("active ban lost on reload")
		}
	}
	if err = another.maintainBans(ctx); err != nil {
		t.Fatal(err)
	}
	if b := one(s, false); b.Hits != 1000 || !b.ExpiresAt.Equal(*first.ExpiresAt) {
		t.Fatal("hits changed duration", b)
	}
	// Advance the stored lease only in the disposable fixture, then boot
	// a new reader, simulating time passing while the Panel was stopped.
	if _, err = s.db.Exec("UPDATE ssh_gateway_bans SET started_at=now()-interval '16 minutes',expires_at=now()-interval '1 minute'"); err != nil {
		t.Fatal(err)
	}
	next := New(s.db, s.ids, s.auth, s.access)
	if err = next.loadProtection(ctx); err != nil {
		t.Fatal(err)
	}
	release, ok := next.admitSSH(ip)
	if !ok {
		t.Fatal("expired ban rejected new client")
	}
	release()
	next.recordSSHFailure(ctx, ip, peer, "password") // after expiry, before cleanup
	if err = next.maintainBans(ctx); err != nil {
		t.Fatal(err)
	}
	if b := one(next, true); b.EndReason != "expired" || b.Hits != 1000 || b.EndedAt == nil || !b.EndedAt.Equal(*b.ExpiresAt) {
		t.Fatal("expiry not recorded", b)
	}
	var events int
	if err = s.db.QueryRow("SELECT count(*) FROM audit_logs WHERE action LIKE 'ssh_gateway.ban.%'").Scan(&events); err != nil || events != 2 {
		t.Fatal("per-hit audit amplification", events, err)
	}
	for range c.MaxFailures - 1 {
		next.recordSSHFailure(ctx, ip, peer, "password")
	}
	if b := one(next, false); b.ExpiresAt.Sub(b.StartedAt) != 30*time.Minute {
		t.Fatal("missing escalation", b)
	}
	c.Exemptions = []string{"2001:db8:abcd::/48"}
	save(c)
	if err = next.loadProtection(ctx); err != nil {
		t.Fatal(err)
	}
	for range c.MaxFailures * 2 {
		next.recordSSHFailure(ctx, ip, peer, "invalid_user")
	}
	if page, err := next.ProtectionBans(ctx, admin, false, 1, 10); err != nil || page.Total != 0 {
		t.Fatal("active exempt ban", page, err)
	}
	if page, err := next.ProtectionBans(ctx, admin, true, 1, 10); err != nil || page.Total != 2 || page.Items[0].EndReason != "policy" {
		t.Fatal("missing policy end", page, err)
	}
}

func TestSSHProtectionPublishAfterExternalChange(t *testing.T) {
	s, admin, save := protectionFixture(t)
	ctx := t.Context()
	c, err := s.Protection(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	c.Mode, c.MaxFailures = "enforce", 1
	c = save(c)
	other := New(s.db, s.ids, s.auth, s.access)
	if err := other.loadProtection(ctx); err != nil {
		t.Fatal(err)
	}
	a, b := netip.MustParseAddr("192.0.2.20"), netip.MustParseAddr("192.0.2.21")
	s.recordSSHFailure(ctx, a, a, "password")
	other.recordSSHFailure(ctx, b, b, "invalid_user")
	for _, ip := range []netip.Addr{a, b} {
		if _, ok := other.admitSSH(ip); ok {
			t.Errorf("missed ban before reconcile for %s", ip)
		}
	}
	c.Exemptions = []string{"::ffff:192.0.2.20"}
	save(c)
	if err := other.maintainBans(ctx); err != nil {
		t.Fatal(err)
	}
	release, ok := other.admitSSH(a)
	if !ok {
		t.Fatal("IPv4 exemption did not release existing ban")
	}
	release()
	if _, ok := other.admitSSH(b); ok {
		t.Fatal("unrelated ban was released")
	}
	history, err := other.ProtectionBans(ctx, admin, true, 1, 10)
	if err != nil || history.Total != 1 || history.Items[0].IP != a.String() || history.Items[0].Hits != 1 {
		t.Fatalf("missed historical hit: %+v, %v", history, err)
	}
}

// An unsuccessful administrative write rolls back both the transition and
// its hit flush. A retry must not drop or double-count those hits.
func TestSSHProtectionHitRollback(t *testing.T) {
	s, admin, save := protectionFixture(t)
	ctx := t.Context()
	c, err := s.Protection(ctx, admin)
	if err != nil {
		t.Fatal(err)
	}
	c.Mode, c.MaxFailures = "enforce", 1
	save(c)
	ip := netip.MustParseAddr("192.0.2.7")
	s.recordSSHFailure(ctx, ip, ip, "password")
	if _, ok := s.admitSSH(ip); ok {
		t.Fatal("expected ban")
	}
	release := BanChange{IP: ip.String(), ReleaseID: uuid.NewString()}
	if err := s.ChangeBan(ctx, admin, "", release, ""); !errors.Is(err, ErrConflict) {
		t.Fatalf("wrong release ID: %v", err)
	}
	if _, ok := s.admitSSH(ip); ok {
		t.Fatal("failed write released IP")
	}
	for range 2 {
		if err := s.maintainBans(ctx); err != nil {
			t.Fatal(err)
		}
	}
	var hits int
	if err := s.db.QueryRow("SELECT hits FROM ssh_gateway_bans WHERE ended_at IS NULL").Scan(&hits); err != nil || hits != 2 {
		t.Fatalf("wrong persisted hits: %d, %v", hits, err)
	}
}
