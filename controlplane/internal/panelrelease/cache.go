// Package panelrelease checks public Panel releases independently of Agent updates.
package panelrelease

import (
	"context"
	"math/rand/v2"
	"strings"
	"sync"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"golang.org/x/mod/semver"
)

type Cache struct {
	mu     sync.RWMutex
	latest releases
	status string
}

type releases struct {
	stable, prerelease string
}

type About struct {
	Current          string   `json:"current"`
	CurrentTag       string   `json:"current_tag,omitempty"`
	Status           string   `json:"status"`
	Stable           string   `json:"stable,omitempty"`
	Prerelease       string   `json:"prerelease,omitempty"`
	StableUpdate     bool     `json:"stable_update,omitempty"`
	PrereleaseUpdate bool     `json:"prerelease_update,omitempty"`
	NotifyTags       []string `json:"notify_tags,omitempty"`
}

// x/mod also accepts abbreviated v1 and v1.2. Only compare full release
// versions, excluding both local and CI development builds.
func version(tag string) string {
	v := "v" + strings.TrimPrefix(tag, "v")
	if !semver.IsValid(v) || semver.Canonical(v)+semver.Build(v) != v {
		return ""
	}
	pre := semver.Prerelease(v)
	if pre == "-dev" || strings.HasPrefix(pre, "-dev-") || strings.HasPrefix(pre, "-dev.") || pre == "-unknown" {
		return ""
	}
	return v
}

func (c *Cache) About(current string, admin bool) About {
	v := version(current)
	out := About{Current: current, CurrentTag: v, Status: "unknown"}
	if c == nil {
		return out
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.status != "" {
		out.Status = c.status
	}
	out.Stable, out.Prerelease = c.latest.stable, c.latest.prerelease
	if !admin || v == "" || out.Status != "ready" {
		return out
	}
	stable, pre := version(out.Stable), version(out.Prerelease)
	out.StableUpdate = semver.Compare(stable, v) > 0
	// Keep the last RC visible, but stop advertising it once superseded.
	out.PrereleaseUpdate = semver.Compare(pre, v) > 0 && semver.Compare(pre, stable) > 0
	if out.StableUpdate {
		out.NotifyTags = append(out.NotifyTags, out.Stable)
	}
	if semver.Prerelease(v) != "" && out.PrereleaseUpdate {
		out.NotifyTags = append(out.NotifyTags, out.Prerelease)
	}
	return out
}

func (c *Cache) Run(ctx context.Context, proxy func(context.Context) (outboundproxy.Config, error)) {
	for ctx.Err() == nil {
		check, cancel := context.WithTimeout(ctx, 30*time.Second)
		cfg, err := proxy(check)
		var latest releases
		var retry time.Time
		if err == nil {
			latest, retry, err = fetch(check, cfg)
		}
		cancel()
		c.record(latest, err)
		delay := 6*time.Hour + rand.N(60*time.Minute) - 30*time.Minute
		select {
		case <-ctx.Done():
			return
		case <-time.After(max(delay, time.Until(retry))):
		}
	}
}

func (c *Cache) record(latest releases, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err == nil {
		c.latest, c.status = latest, "ready"
	} else if c.status != "" {
		c.status = "stale"
	}
}
