package oauth

import (
	"bytes"
	"context"
	"database/sql"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	"image/png"
	"io"
	"mime"
	"net/http"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/secrets"
	"golang.org/x/image/draw"
)

// GrantLogo checks the same ownership and visibility rules as the grants list.
// The caller cannot specify an outbound address, even on a cache hit.
func (s *Service) GrantLogo(ctx context.Context, actor *auth.User, id idgen.ID) ([]byte, error) {
	if actor == nil || actor.ID <= 0 {
		return nil, authz.ErrNotFound
	}
	g, err := scanGrant(s.db.QueryRowContext(ctx, selectGrant+visibleGrant+" AND g.id=$2", actor.ID, id))
	if err == ErrInvalidGrant {
		return nil, authz.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.clientLogo(ctx, g.ClientID), nil
}

// ConsentLogo may only read a pending request already bound by Consent.
// An image request must never claim a pending authorization for a session.
func (s *Service) ConsentLogo(ctx context.Context, actor *auth.User, session, handle string) ([]byte, error) {
	if actor == nil || actor.ID <= 0 || session == "" || len(handle) != 64 {
		return nil, authz.ErrNotFound
	}
	var id string
	err := s.db.QueryRowContext(ctx, `SELECT r.client_id FROM mcp_oauth_requests r JOIN sessions s ON s.id=r.session_hash
 WHERE r.request_hash=$1 AND s.id=$2 AND s.user_id=$3 AND r.expires_at>now() AND s.expires_at>now() AND s.revoked_at IS NULL`, secrets.Hash(handle), secrets.Hash(session), actor.ID).Scan(&id)
	if err == sql.ErrNoRows {
		return nil, authz.ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return s.clientLogo(ctx, id), nil
}

func (s *Service) clientLogo(ctx context.Context, id string) []byte {
	if registration(id) != "cimd" {
		return nil
	}
	return s.logos.Get(ctx, id)
}

// Cache only sanitized images. A cache miss can resolve old grants without
// storing remote URLs or sharing cached metadata with the authorization flow.
func (s *Service) fetchLogo(ctx context.Context, id string) []byte {
	client, err := s.fetchMetadata(ctx, id)
	if err != nil || client.LogoURI == "" {
		return nil
	}
	resp, err := s.fetchPublic(ctx, client.LogoURI, "image/png, image/jpeg, image/gif")
	if err != nil {
		return nil
	}
	defer resp.Body.Close()
	return logoPNG(resp)
}

func logoPNG(resp *http.Response) []byte {
	const maxBytes = 1 << 20
	if resp.StatusCode != http.StatusOK || resp.ContentLength > maxBytes {
		return nil
	}
	media, _, err := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	if err != nil || (media != "image/png" && media != "image/jpeg" && media != "image/gif") {
		return nil
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxBytes+1))
	if err != nil || len(raw) > maxBytes {
		return nil
	}
	cfg, format, err := image.DecodeConfig(bytes.NewReader(raw))
	if err != nil || media != "image/"+format || cfg.Width < 1 || cfg.Height < 1 || max(cfg.Width, cfg.Height) > 2048 {
		return nil
	}
	src, _, err := image.Decode(bytes.NewReader(raw))
	if err != nil {
		return nil
	}
	if side := max(cfg.Width, cfg.Height); side > 96 {
		dst := image.NewNRGBA(image.Rect(0, 0, max(1, cfg.Width*96/side), max(1, cfg.Height*96/side)))
		draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
		src = dst
	}
	var out bytes.Buffer
	if png.Encode(&out, src) != nil {
		return nil
	}
	return out.Bytes()
}
