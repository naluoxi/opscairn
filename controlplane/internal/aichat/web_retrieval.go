package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
)

// PublicWebError only exposes static messages. An unknown error must go
// through the caller's generic error mapping, never err.Error().
func PublicWebError(err error) (code, message, reason string) {
	switch {
	case errors.Is(err, errWebURL):
		code, message, reason = "public_input_required", "请提供格式正确且使用默认端口的 HTTP 或 HTTPS 网页地址", "web_invalid_url"
	case errors.Is(err, errWebDNS):
		code, message, reason = "web_dns_failed", "网页域名解析失败", "web_dns_failed"
	case errors.Is(err, errWebNonPublic):
		code, message, reason = "public_input_required", "网页域名解析到了非公网地址", "web_non_public_address"
	case errors.Is(err, errWebRejected):
		reason = "web_disclosure_rejected"
		code, message = "public_input_required", "只能向 Tavily 发送公开查询或公开网页地址，请勿发送资产资料、私有地址或凭据"
		if rejection, ok := errors.AsType[*webRejection](err); ok {
			message = rejection.message
		}
	case errors.Is(err, errWebUnavailable):
		code, message = "web_unavailable", "网页工具需要管理员配置 Tavily"
	case errors.Is(err, errWebExtraction):
		code, message = "web_page_unavailable", "Tavily 未能提取指定网页，请核对原链接"
	case errors.Is(err, errWebProvider):
		code, message = "web_provider_failed", "Tavily 未返回有效结果"
	}
	return
}

func PublicWebErrorCategory(err error) string {
	if rejection, ok := errors.AsType[*webRejection](err); ok {
		return rejection.category
	}
	return ""
}

// webRetrieval shares disclosure rules and the provider boundary, while
// keeping ownership checks, history and citation IDs local to each caller.
type webRetrieval struct {
	service *Service
	history func(string) error
	check   func(context.Context) error
	publish func([]WebSource) ([]WebSource, error)
}

func (w webRetrieval) execute(ctx context.Context, call aitools.Call) (aitools.Outcome, error) {
	switch call.Name {
	case aitools.WebSearchTool:
		return w.search(ctx, call)
	case aitools.WebFetchTool:
		return w.fetch(ctx, call)
	default:
		return aitools.Outcome{}, aitools.ErrInvalid
	}
}

func (s *Service) webConfig(ctx context.Context) ([]byte, int, error) {
	if s == nil || s.web == nil || s.settings == nil {
		return nil, 0, errWebUnavailable
	}
	key, limit, err := s.settings.WebSearchConfig(ctx)
	if err != nil || len(key) == 0 || limit < 1 || limit > 20 {
		clear(key)
		return nil, 0, errWebUnavailable
	}
	return key, limit, nil
}

func (s *Service) WebAvailable(ctx context.Context) bool {
	key, _, err := s.webConfig(ctx)
	clear(key)
	return err == nil
}

// ExecutePublicWeb consumes a grant's bounded history. The caller owns the
// grant and work session, and supplies a live validator and fresh decrypted
// buffers. Those buffers are cleared after comparison, including on failure.
func (s *Service) ExecutePublicWeb(ctx context.Context, actor *auth.User, call aitools.Call,
	history func(context.Context) ([]json.RawMessage, error), check func(context.Context) error) (aitools.Outcome, error) {
	id, err := strconv.ParseInt(call.ID, 10, 64)
	if err != nil || id <= 0 || !isWebTool(call.Name) || call.SessionToken != "" {
		return aitools.Outcome{}, aitools.ErrInvalid
	}
	if actor == nil || actor.ID <= 0 || check == nil || history == nil {
		return aitools.Outcome{}, aitools.ErrContextRevoked
	}
	if !s.Enabled() || s.web == nil || s.settings == nil {
		return aitools.Outcome{}, errWebUnavailable
	}
	guard := func(ctx context.Context) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if check(ctx) != nil || s.user(ctx, actor) != nil {
			return aitools.ErrContextRevoked
		}
		return nil
	}
	if err := guard(ctx); err != nil {
		return aitools.Outcome{}, err
	}
	web := webRetrieval{
		service: s,
		check:   guard,
		history: func(text string) error {
			messages, err := history(ctx)
			defer func() {
				for _, message := range messages {
					clear(message)
				}
			}()
			if err != nil {
				return aitools.ErrContextRevoked
			}
			for _, message := range messages {
				if !json.Valid(message) || matchesDisclosureJSON(text, message) {
					return errWebContext
				}
			}
			return nil
		},
		publish: func(items []WebSource) ([]WebSource, error) {
			catalog := webCatalog{byURL: make(map[string]WebSource)}
			results, _ := catalog.register("W"+strconv.FormatInt(id, 36), items)
			return results, nil
		},
	}
	out, err := web.execute(ctx, call)
	if err != nil {
		if code, _, _ := PublicWebError(err); code != "" || errors.Is(err, aitools.ErrInvalid) || errors.Is(err, aitools.ErrResultTooLarge) ||
			errors.Is(err, aitools.ErrContextRevoked) || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			return aitools.Outcome{}, err
		}
		return aitools.Outcome{}, errWebUnavailable
	}
	if len(out.Data) > aitools.MaxResultBytes {
		return aitools.Outcome{}, aitools.ErrResultTooLarge
	}
	return out, nil
}
