package jdbcworker

import (
	"errors"
	"net/url"
	"path"
	"strconv"
	"strings"

	"github.com/naluoxi/opscairn/controlplane/internal/outboundproxy"
)

const MavenCentral = "https://repo.maven.apache.org/maven2"

var ErrRepository = errors.New("请填写不含凭据、查询参数或片段的 HTTPS 仓库地址")

type DownloadConfig struct {
	Repository string
	Proxy      outboundproxy.Config
}

func RepositoryBase(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return MavenCentral, nil
	}
	u, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || u.Scheme != "https" || u.Hostname() == "" || u.User != nil ||
		strings.ContainsAny(raw, "?#\\") {
		return "", ErrRepository
	}
	port := u.Port()
	if port != "" {
		n, err := strconv.Atoi(port)
		if err != nil || n < 1 || n > 65535 {
			return "", ErrRepository
		}
	}
	escaped := strings.ToLower(u.EscapedPath())
	if strings.HasSuffix(u.Host, ":") || strings.Contains(escaped, "%2f") || strings.ContainsAny(u.Path, "%\\\r\n\x00") {
		return "", ErrRepository
	}
	p := strings.TrimSuffix(u.Path, "/")
	if p != "" && path.Clean(p) != p {
		return "", ErrRepository
	}
	u.Path, u.RawPath = p, ""
	return u.String(), nil
}
