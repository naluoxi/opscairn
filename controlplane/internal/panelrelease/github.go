package panelrelease

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
	"golang.org/x/mod/semver"
)

const endpoint = "https://api.github.com/repos/naluoxi/opscairn/releases?per_page=100"

var errUnavailable = errors.New("GitHub releases unavailable")

func fetch(ctx context.Context, proxy outboundproxy.Config) (releases, time.Time, error) {
	client, closeIdle, err := proxy.Client(&http.Client{
		Timeout:       15 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	})
	if err != nil {
		return releases{}, time.Time{}, err
	}
	defer closeIdle()
	return list(ctx, client)
}

func list(ctx context.Context, client *http.Client) (releases, time.Time, error) {
	var latest releases
	// GitHub orders releases by date, not version. Only publish complete scans.
	for page := 1; page <= 20; page++ {
		target := endpoint
		if page > 1 {
			target += "&page=" + strconv.Itoa(page)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
		if err != nil {
			return releases{}, time.Time{}, err
		}
		req.Header.Set("Accept", "application/vnd.github+json")
		req.Header.Set("User-Agent", "OpsCairn-Panel")
		resp, err := client.Do(req)
		if err != nil {
			return releases{}, time.Time{}, errUnavailable
		}
		retry, err := latest.readPage(resp)
		if err != nil {
			return releases{}, retry, err
		}
		// Follow pagination on the fixed API endpoint only.
		if !strings.Contains(strings.Join(resp.Header.Values("Link"), ","), `rel="next"`) {
			return latest, time.Time{}, nil
		}
	}
	return releases{}, time.Time{}, errUnavailable
}

func (latest *releases) readPage(resp *http.Response) (time.Time, error) {
	defer resp.Body.Close()
	if resp.StatusCode == http.StatusForbidden || resp.StatusCode == http.StatusTooManyRequests {
		return retryAfter(resp.Header), errUnavailable
	}
	if resp.StatusCode != http.StatusOK {
		return time.Time{}, errUnavailable
	}
	var page []struct {
		Tag        string `json:"tag_name"`
		Draft      bool   `json:"draft"`
		Prerelease bool   `json:"prerelease"`
	}
	const limit = 16 << 20
	body, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil || len(body) > limit || json.Unmarshal(body, &page) != nil || page == nil {
		return time.Time{}, errUnavailable
	}
	for _, item := range page {
		if item.Draft {
			continue
		}
		best := &latest.stable
		if item.Prerelease {
			best = &latest.prerelease
		}
		if semver.Compare(version(item.Tag), version(*best)) > 0 {
			*best = item.Tag
		}
	}
	return time.Time{}, nil
}

func retryAfter(h http.Header) time.Time {
	value := h.Get("Retry-After")
	retry, _ := http.ParseTime(value)
	if seconds, err := strconv.ParseUint(value, 10, 32); err == nil {
		retry = time.Now().Add(time.Duration(seconds) * time.Second)
	}
	if reset, err := strconv.ParseInt(h.Get("X-RateLimit-Reset"), 10, 64); err == nil && time.Unix(reset, 0).After(retry) {
		retry = time.Unix(reset, 0)
	}
	return retry
}
