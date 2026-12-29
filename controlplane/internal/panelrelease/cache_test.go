package panelrelease

import (
	"context"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

func TestAbout(t *testing.T) {
	const stable = "v1.0.0"
	const rc = "v1.1.0-rc.10"
	for _, tt := range []struct {
		name, current, pre      string
		stableUpdate, preUpdate bool
		notify                  []string
	}{
		{"stable and superseded RC", "v0.9.0", "v1.0.0-rc.1", true, false, []string{stable}},
		{"stable both newer", "v0.9.0", rc, true, true, []string{stable}},
		{"stable only RC", stable, rc, false, true, nil},
		{"RC numeric", "v1.1.0-rc.2", rc, false, true, []string{rc}},
		{"RC to final", "v1.0.0-rc.1", "v1.0.0-rc.2", true, false, []string{stable}},
		{"RC both newer", "v1.0.0-rc.1", rc, true, true, []string{stable, rc}},
		{"no update", stable, "v1.0.0-rc.2", false, false, nil},
		{"build metadata", "1.0.0+local", "", false, false, nil},
		{"no downgrade", "v1.1.0-rc.11", rc, false, false, nil},
		{"dev", "0.0.1-dev", rc, false, false, nil},
		{"CI", "v0.0.1-dev-abcdef", rc, false, false, nil},
		{"unknown", "unknown", rc, false, false, nil},
		{"invalid", "v0.9", rc, false, false, nil},
		{"leading zero", "v0.9.0-rc.01", rc, false, false, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var cache Cache
			cache.record(releases{stable, tt.pre}, nil)
			got := cache.About(tt.current, true)
			if got.Current != tt.current || got.StableUpdate != tt.stableUpdate || got.PrereleaseUpdate != tt.preUpdate || !slices.Equal(got.NotifyTags, tt.notify) {
				t.Fatalf("unexpected about: %+v", got)
			}
			member := cache.About(tt.current, false)
			if member.Stable != stable || member.Prerelease != tt.pre || member.StableUpdate || member.PrereleaseUpdate || len(member.NotifyTags) > 0 {
				t.Fatalf("member saw update or missing versions: %+v", member)
			}
		})
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestPaginationAndCache(t *testing.T) {
	var cache Cache
	var calls int
	client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
		calls++
		if req.Method != "GET" || req.Header.Get("Authorization") != "" {
			t.Fatal("expected anonymous GET")
		}
		resp := &http.Response{StatusCode: 200, Header: http.Header{}}
		switch req.URL.String() {
		case endpoint:
			resp.Header.Set("Link", `<https://other.invalid>; rel="next"`)
			resp.Body = io.NopCloser(strings.NewReader(`[{"tag_name":"v8.0.0","draft":true},{"tag_name":"v1.0.9"},{"tag_name":"v1.1.0-rc.10","prerelease":true,"body":"ignored"}]`))
		case endpoint + "&page=2":
			if calls > 2 {
				return nil, errors.New("network failure")
			}
			resp.Body = io.NopCloser(strings.NewReader(`[{"tag_name":"v1.0.10"},{"tag_name":"v1.1.0-rc.2","prerelease":true},{"tag_name":"v7.0"},{"tag_name":"bad"}]`))
		default:
			t.Fatalf("unexpected request: %s", req.URL)
		}
		return resp, nil
	})}
	cache.record(releases{}, errUnavailable)
	if got := cache.About("v1.0.0", true); got.Status != "unknown" || got.Stable != "" {
		t.Fatal(got)
	}
	latest, _, err := list(context.Background(), client)
	cache.record(latest, err)
	for range 10 {
		got := cache.About("v1.0.0", true)
		if got.Status != "ready" || got.Stable != "v1.0.10" || got.Prerelease != "v1.1.0-rc.10" || !got.StableUpdate || calls != 2 {
			t.Fatalf("cache: %+v, calls %d", got, calls)
		}
	}
	latest, _, err = list(context.Background(), client)
	cache.record(latest, err)
	if got := cache.About("v1.0.0", true); err == nil || got.Status != "stale" || got.Stable != "v1.0.10" || got.StableUpdate || got.PrereleaseUpdate || len(got.NotifyTags) != 0 {
		t.Fatalf("partial result replaced cache: %+v", got)
	}
}

func TestRateLimit(t *testing.T) {
	reset := time.Now().UTC().Truncate(time.Second).Add(12 * time.Hour)
	for _, tc := range []struct {
		code         int
		after, limit string
	}{
		{403, "60", strconv.FormatInt(reset.Unix(), 10)},
		{429, reset.Format(http.TimeFormat), ""},
		{429, "43200", ""},
	} {
		calls := 0
		client := &http.Client{Transport: roundTrip(func(req *http.Request) (*http.Response, error) {
			calls++
			h := http.Header{}
			h.Set("Retry-After", tc.after)
			h.Set("X-RateLimit-Reset", tc.limit)
			return &http.Response{StatusCode: tc.code, Header: h, Body: http.NoBody}, nil
		})}
		_, retry, err := list(context.Background(), client)
		if err == nil || calls != 1 || retry.Before(reset) || retry.After(reset.Add(2*time.Second)) {
			t.Fatalf("%d: calls=%d retry=%v err=%v", tc.code, calls, retry, err)
		}
	}
}

func TestCheckSchedule(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		var cache Cache
		var calls atomic.Int32
		go cache.Run(ctx, func(check context.Context) (outboundproxy.Config, error) {
			if deadline, ok := check.Deadline(); !ok || time.Until(deadline) > 30*time.Second {
				t.Error("missing check deadline")
			}
			calls.Add(1)
			return outboundproxy.Config{}, errUnavailable
		})
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("startup checks: %d", calls.Load())
		}
		time.Sleep(5*time.Hour + 29*time.Minute)
		synctest.Wait()
		if calls.Load() != 1 {
			t.Fatalf("early retry after failure: %d checks", calls.Load())
		}
		time.Sleep(62 * time.Minute)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("expected a second check, got %d", calls.Load())
		}
		cancel()
		time.Sleep(7 * time.Hour)
		synctest.Wait()
		if calls.Load() != 2 {
			t.Fatalf("extra check after cancellation: %d", calls.Load())
		}
	})
}
