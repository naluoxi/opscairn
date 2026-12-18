package systemsettings

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

var (
	ghProxyPattern     = regexp.MustCompile(`(?i)^https://([a-z0-9.-]+|\[[a-f0-9:]+\])(:[0-9]+)?(/[a-z0-9._~/-]*)?$`)
	gitHubAssetPattern = regexp.MustCompile(`^https://github\.com/naluoxi/opscairn/releases/download/v[0-9]+\.[0-9]+\.[0-9]+(-rc\.[0-9]+)?/[a-zA-Z0-9][a-zA-Z0-9._-]*$`)
	errGitHubAsset     = errors.New("GitHub release asset download failed")
)

func normalizeGHProxy(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	if len(raw) > 2048 || !ghProxyPattern.MatchString(raw) {
		return "", ErrInvalid
	}
	u, err := url.Parse(raw)
	if err != nil || strings.Trim(u.Hostname(), ".") == "" {
		return "", ErrInvalid
	}
	if strings.HasPrefix(u.Host, "[") && net.ParseIP(u.Hostname()) == nil {
		return "", ErrInvalid
	}
	if u.Port() != "" {
		port, err := strconv.ParseUint(u.Port(), 10, 16)
		if err != nil || port == 0 {
			return "", ErrInvalid
		}
	}
	for _, segment := range strings.Split(u.Path, "/") {
		if segment == "." || segment == ".." {
			return "", ErrInvalid
		}
	}
	return strings.TrimRight(u.String(), "/"), nil
}

// OpenGitHubAsset reads the current administrator settings on a cache miss.
// The caller supplies the download deadline and verifies the size and digest.
func (s *Service) OpenGitHubAsset(ctx context.Context, asset string) (io.ReadCloser, error) {
	prefix, proxy, _, err := s.gitHubDownloadConfig(ctx)
	if err != nil {
		return nil, err
	}
	return openGitHubAsset(ctx, proxy, prefix, asset, 0)
}

// ProbeGitHubAsset uses an unsaved draft without changing the cache or stored proxy.
func (s *Service) ProbeGitHubAsset(ctx context.Context, in GitHubDownloadInput, asset string, size int64) (bool, error) {
	if size <= 0 {
		return false, ErrInvalid
	}
	entry, version, err := gitHubDownloadRow(s.db.QueryRowContext(ctx, gitHubDownloadSelect, gitHubDownloadKey))
	if err != nil {
		return false, err
	}
	proxy, err := s.applyGitHubInput(&entry, version, in)
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	body, err := openGitHubAsset(ctx, proxy, entry.GHProxy, asset, size)
	if err != nil {
		return false, nil
	}
	defer body.Close()
	var header [3]byte
	_, err = io.ReadFull(body, header[:])
	return err == nil && header == [3]byte{0x1f, 0x8b, 0x08}, nil
}

func openGitHubAsset(ctx context.Context, proxy outboundproxy.Config, prefix, asset string, probeSize int64) (io.ReadCloser, error) {
	base := &http.Client{Transport: &http.Transport{
		Proxy:                 http.ProxyFromEnvironment,
		DisableKeepAlives:     true,
		DisableCompression:    true,
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 30 * time.Second,
	}}
	client, release, err := proxy.Client(base)
	if err != nil {
		return nil, err
	}
	defer release()
	return fetchGitHubAsset(ctx, client, prefix, asset, probeSize)
}

func fetchGitHubAsset(ctx context.Context, client *http.Client, prefix, asset string, probeSize int64) (io.ReadCloser, error) {
	if !gitHubAssetPattern.MatchString(asset) {
		return nil, errGitHubAsset
	}
	prefix, err := normalizeGHProxy(prefix)
	if err != nil {
		return nil, err
	}
	target := asset
	if prefix != "" {
		target = prefix + "/" + asset
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, errGitHubAsset
	}
	if probeSize > 0 {
		req.Header.Set("Range", "bytes=0-2")
	}
	// GHProxy may relay the asset or return GitHub's signed CDN redirect.
	// Never let an upstream redirect select another network destination.
	download := *client
	download.CheckRedirect = func(next *http.Request, via []*http.Request) error {
		next.Header.Del("Referer")
		u := next.URL
		if len(via) > 5 || u.Scheme != "https" || u.User != nil {
			return errGitHubAsset
		}
		switch u.Host {
		case "release-assets.githubusercontent.com", "objects.githubusercontent.com", "github-releases.githubusercontent.com":
			return nil
		}
		if u.String() == asset {
			return nil
		}
		return errGitHubAsset
	}
	resp, err := download.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		// A url.Error may include a signed URL or proxy diagnostics.
		return nil, errGitHubAsset
	}
	valid := resp.StatusCode == http.StatusOK
	if probeSize > 0 {
		// Mirrors may ignore Range. Only read the gzip header in either case.
		valid = (valid && (resp.ContentLength < 0 || resp.ContentLength == probeSize)) ||
			(resp.StatusCode == http.StatusPartialContent && resp.Header.Get("Content-Range") == "bytes 0-2/"+strconv.FormatInt(probeSize, 10))
	}
	if !valid {
		resp.Body.Close()
		return nil, errGitHubAsset
	}
	return resp.Body, nil
}
