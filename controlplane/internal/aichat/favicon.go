package aichat

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/iconcache"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const faviconMaxResponse = 32 * 1024
const googleFaviconEndpoint = "https://www.google.com/s2/favicons"

// Identical placeholder bytes observed from multiple S2 no-icon responses.
const googleFallbackSHA256 = "59bfe9bc385ad69f50793ce4a53397316d7a875a7148a63c16df9b674c6cda64"

func webSourceTurnID(sourceID string) (idgen.ID, bool) {
	if len(sourceID) < 4 || len(sourceID) > 20 || sourceID[0] != 'W' {
		return 0, false
	}
	scope, ordinal, ok := strings.Cut(sourceID[1:], ".")
	turn, err := strconv.ParseInt(scope, 36, 64)
	if !ok || err != nil || turn <= 0 || scope != strconv.FormatInt(turn, 36) {
		return 0, false
	}
	index, err := strconv.Atoi(ordinal)
	return idgen.ID(turn), err == nil && index > 0 && index <= webSourceLimit && ordinal == strconv.Itoa(index)
}

// SourceIcon authorizes the original saved source before looking in the shared
// hostname cache. Browser input is an opaque source ID, never an outbound URL.
func (s *Service) SourceIcon(ctx context.Context, actor *auth.User, sourceID string) ([]byte, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, authz.ErrDenied
	}
	turn, ok := webSourceTurnID(sourceID)
	if !ok || s.favicons == nil {
		return nil, authz.ErrNotFound
	}
	var sourceURL string
	err := s.db.QueryRowContext(ctx, `SELECT src->>'url'
FROM ai_turns t
JOIN ai_conversations c ON c.id=t.conversation_id
JOIN users u ON u.id=c.user_id AND u.enabled
CROSS JOIN LATERAL jsonb_array_elements(t.segments) AS seg
CROSS JOIN LATERAL jsonb_array_elements(COALESCE(seg->'web_sources', '[]'::jsonb)) AS src
WHERE t.id=$1 AND u.id=$2 AND seg->>'type'='web_sources' AND src->>'id'=$3
AND COALESCE(NULLIF(src->>'origin_id', ''), src->>'id')=$3 LIMIT 1`, turn, actor.ID, sourceID).Scan(&sourceURL)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, authz.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	host := faviconHostname(sourceURL)
	if host == "" {
		return nil, nil
	}
	return s.favicons.Get(ctx, host), nil
}

func faviconHostname(sourceURL string) string {
	normalized, valid := publicWebURL(sourceURL)
	if !valid {
		return ""
	}
	parsed, err := url.Parse(normalized)
	if err != nil {
		return ""
	}
	host := parsed.Hostname()
	if len(host) > 253 {
		return ""
	}
	for _, label := range strings.Split(host, ".") {
		if len(label) > 63 {
			return ""
		}
	}
	return host
}

func (s *Service) fetchSourceIcon(ctx context.Context, host string) []byte {
	if s.settings == nil || s.web.checkPublicDNS(ctx, host) != nil {
		return nil
	}
	proxy, err := s.settings.IconServiceProxy(ctx)
	if err != nil {
		return nil
	}
	return fetchGoogleIcon(ctx, s.faviconClient, proxy, host)
}

func newFaviconClient() *http.Client {
	transport := http.DefaultTransport.(*http.Transport).Clone()
	transport.DisableCompression = true
	transport.MaxResponseHeaderBytes = 16 * 1024
	return &http.Client{Transport: transport, Timeout: iconcache.FetchLimit}
}

func googleIconRedirect(request *http.Request, via []*http.Request, host string) error {
	target := request.URL
	if len(via) != 1 || target.Scheme != "https" || target.User != nil || target.Opaque != "" ||
		target.EscapedPath() != "/faviconV2" || target.Fragment != "" {
		return http.ErrUseLastResponse
	}
	switch target.Host {
	case "t0.gstatic.com", "t1.gstatic.com", "t2.gstatic.com", "t3.gstatic.com":
	default:
		return http.ErrUseLastResponse
	}
	// The observed S2 redirect's parameters are fixed except for the approved
	// hostname. Rebuild them so upstream cannot supply a different target URL.
	target.RawQuery = url.Values{
		"client": {"SOCIAL"}, "type": {"FAVICON"}, "fallback_opts": {"TYPE,SIZE,URL"},
		"url": {"http://" + host}, "size": {"32"},
	}.Encode()
	target.ForceQuery = false
	request.Header.Del("Referer")
	return nil
}

func fetchGoogleIcon(ctx context.Context, base *http.Client, proxy outboundproxy.Config, host string) []byte {
	client, release, err := proxy.Client(base)
	if err != nil {
		return nil
	}
	defer release()
	requestClient := *client
	requestClient.CheckRedirect = func(req *http.Request, via []*http.Request) error {
		return googleIconRedirect(req, via, host)
	}
	uri := googleFaviconEndpoint + "?" + url.Values{"domain": {host}, "sz": {"32"}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, uri, nil)
	if err != nil {
		return nil
	}
	response, err := requestClient.Do(request)
	if err != nil {
		return nil
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK || response.ContentLength > faviconMaxResponse {
		return nil
	}
	media, _, err := mime.ParseMediaType(response.Header.Get("Content-Type"))
	if err != nil || (media != "image/png" && media != "image/jpeg" && media != "image/gif") {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(response.Body, faviconMaxResponse+1))
	if err != nil || len(raw) > faviconMaxResponse || fmt.Sprintf("%x", sha256.Sum256(raw)) == googleFallbackSHA256 {
		return nil
	}
	config, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || media != "image/"+format || config.Width < 1 || config.Height < 1 || config.Width > 64 || config.Height > 64 {
		return nil
	}
	decoded, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	var encoded bytes.Buffer
	if err := png.Encode(&encoded, decoded); err != nil || encoded.Len() > faviconMaxResponse {
		return nil
	}
	return encoded.Bytes()
}
