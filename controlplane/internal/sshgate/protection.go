package sshgate

import (
	"context"
	"log"
	"net/netip"
	"strings"
	"sync"
	"time"
)

type ProtectionConfig struct {
	Version        string   `json:"version,omitempty"`
	Mode           string   `json:"mode"`
	ProxyEnabled   bool     `json:"proxy_enabled"`
	TrustedProxies []string `json:"trusted_proxies"`
	Exemptions     []string `json:"exemptions"`
	WindowMinutes  int      `json:"window_minutes"`
	MaxFailures    int      `json:"max_failures"`
	BanMinutes     int      `json:"ban_minutes"`
	MaxBanMinutes  int      `json:"max_ban_minutes"`
	RepeatDays     int      `json:"repeat_days"`
	MaxPending     int      `json:"max_pending"`
}

type sourcePolicy struct {
	ProtectionConfig
	trusted, exempt []netip.Prefix
}

func validSourceIP(ip netip.Addr) bool {
	return ip.IsLoopback() || ip.IsGlobalUnicast() || ip.IsLinkLocalUnicast()
}

func parseSourceIP(raw string) (netip.Addr, error) {
	ip, err := netip.ParseAddr(raw)
	if err != nil || ip.Zone() != "" || !validSourceIP(ip.Unmap()) {
		return netip.Addr{}, ErrInvalid
	}
	return ip.Unmap(), nil
}

// Never widen a proxy's authority by silently masking host bits.
func sourceRanges(list []string, trusted bool) ([]netip.Prefix, error) {
	if len(list) > 128 {
		return nil, ErrInvalid
	}
	out := make([]netip.Prefix, 0, len(list))
	for _, raw := range list {
		var p netip.Prefix
		if strings.Contains(raw, "/") {
			var err error
			p, err = netip.ParsePrefix(raw)
			if err != nil || p != p.Masked() || p.Addr().Is4In6() || p.Addr().IsMulticast() {
				return nil, ErrInvalid
			}
			if trusted && (p.Bits() == 0 || p.IsSingleIP() && !validSourceIP(p.Addr())) {
				return nil, ErrInvalid
			}
		} else {
			ip, err := parseSourceIP(raw)
			if err != nil {
				return nil, err
			}
			p = netip.PrefixFrom(ip, ip.BitLen())
		}
		out = append(out, p)
	}
	return out, nil
}

func compileProtection(c ProtectionConfig) (*sourcePolicy, error) {
	if (c.Mode != "off" && c.Mode != "observe" && c.Mode != "enforce") ||
		c.ProxyEnabled && len(c.TrustedProxies) == 0 ||
		c.WindowMinutes < 1 || c.WindowMinutes > 1440 || c.MaxFailures < 1 || c.MaxFailures > 100 ||
		c.BanMinutes < 1 || c.MaxBanMinutes < c.BanMinutes || c.MaxBanMinutes > 43200 ||
		c.RepeatDays < 1 || c.RepeatDays > 365 || c.MaxPending < 1 || c.MaxPending > 64 {
		return nil, ErrInvalid
	}
	if c.TrustedProxies == nil {
		c.TrustedProxies = []string{}
	}
	if c.Exemptions == nil {
		c.Exemptions = []string{}
	}
	p := &sourcePolicy{ProtectionConfig: c}
	var err error
	if p.trusted, err = sourceRanges(c.TrustedProxies, true); err != nil {
		return nil, err
	}
	if p.exempt, err = sourceRanges(c.Exemptions, false); err != nil {
		return nil, err
	}
	return p, nil
}

func inRanges(ip netip.Addr, ranges []netip.Prefix) bool {
	for _, prefix := range ranges {
		if prefix.Contains(ip) {
			return true
		}
	}
	return false
}

func (p *sourcePolicy) tracks(ip netip.Addr) bool {
	return p.Mode != "off" && !inRanges(ip, p.exempt)
}

func (p *sourcePolicy) duration(prior int) time.Duration {
	minutes := p.BanMinutes
	for ; prior > 0 && minutes < p.MaxBanMinutes; prior-- {
		minutes *= 2
	}
	return time.Duration(min(minutes, p.MaxBanMinutes)) * time.Minute
}

type activeBan struct {
	id       string
	observed bool
	until    time.Time
}

func (b activeBan) active(now time.Time) bool {
	return b.id != "" && (b.until.IsZero() || now.Before(b.until))
}

// Database operations are serialized separately. The accept path only acquires
// mu, never waits on the database and never writes one audit row per hit.
type loginProtection struct {
	writes     sync.Mutex
	mu         sync.Mutex
	policy     *sourcePolicy
	generation int64
	active     map[netip.Addr]activeBan
	hits       map[string]int64
	pending    map[netip.Addr]int
	failures   map[netip.Addr][]time.Time
}

func (s *Service) proxyPolicy(peer netip.Addr) (enabled, trusted, ready bool) {
	g := &s.protection
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.policy
	if p == nil {
		return false, false, false
	}
	return p.ProxyEnabled, p.ProxyEnabled && inRanges(peer.Unmap(), p.trusted), true
}

func (s *Service) admitSSH(ip netip.Addr) (func(), bool) {
	g := &s.protection
	ip = ip.Unmap()
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.policy == nil || !ip.IsValid() {
		return nil, false
	}
	if b := g.active[ip]; b.active(time.Now()) {
		g.hits[b.id]++
		if !b.observed {
			return nil, false
		}
	}
	if g.pending[ip] >= g.policy.MaxPending {
		return nil, false
	}
	g.pending[ip]++
	return func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		g.pending[ip]--
		if g.pending[ip] == 0 {
			delete(g.pending, ip)
		}
	}, true
}

// A window holds at most MaxFailures timestamps. Bound the number of sources
// too, including in observation mode, under a churn of short-lived addresses.
const maxFailureWindows = 16384

func (g *loginProtection) failed(ip netip.Addr, now time.Time) *sourcePolicy {
	g.mu.Lock()
	defer g.mu.Unlock()
	p := g.policy
	if p == nil || !p.tracks(ip) || g.active[ip].active(now) {
		return nil
	}
	w := g.failures[ip]
	if len(w) == 0 && len(g.failures) >= maxFailureWindows {
		for other := range g.failures {
			delete(g.failures, other)
			break
		}
	}
	cutoff := now.Add(-time.Duration(p.WindowMinutes) * time.Minute)
	for len(w) > 0 && !w[0].After(cutoff) {
		w = w[1:]
	}
	if len(w) >= p.MaxFailures {
		w = w[1:]
	}
	w = append(w, now)
	g.failures[ip] = w
	if len(w) < p.MaxFailures {
		return nil
	}
	return p
}

func (s *Service) recordSSHFailure(ctx context.Context, ip, peer netip.Addr, reason string) {
	ip, peer = ip.Unmap(), peer.Unmap()
	g := &s.protection
	p := g.failed(ip, time.Now())
	if p == nil {
		return
	}
	// Only a threshold crossing needs storage. Recheck after competing
	// handshakes, policy changes or a release, without holding mu during I/O.
	g.writes.Lock()
	defer g.writes.Unlock()
	g.mu.Lock()
	current := g.policy == p && len(g.failures[ip]) >= p.MaxFailures
	g.mu.Unlock()
	if !current {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.autoBan(ctx, p, ip, peer, reason); err != nil {
		log.Printf("[ssh] failed to persist login protection event: %T", err)
	}
}

func (s *Service) runProtection(ctx context.Context) {
	ticker := time.NewTicker(5 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			flush, cancel := context.WithTimeout(context.Background(), 3*time.Second)
			if err := s.maintainBans(flush); err != nil {
				log.Printf("[ssh] final ban cleanup failed: %T", err)
			}
			cancel()
			return
		case now := <-ticker.C:
			g := &s.protection
			g.mu.Lock()
			if p := g.policy; p != nil {
				cutoff := now.Add(-time.Duration(p.WindowMinutes) * time.Minute)
				for ip, w := range g.failures {
					if len(w) == 0 || !w[len(w)-1].After(cutoff) {
						delete(g.failures, ip)
					}
				}
			}
			g.mu.Unlock()
			tick, cancel := context.WithTimeout(ctx, 4*time.Second)
			if err := s.maintainBans(tick); err != nil && ctx.Err() == nil {
				log.Printf("[ssh] ban cleanup failed: %T", err)
			}
			cancel()
		}
	}
}
