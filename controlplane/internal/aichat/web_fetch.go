package aichat

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"strings"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
	"github.com/naluoxi/opscairn/controlplane/internal/publicnet"
)

var (
	errWebDNS        = errors.New("web DNS lookup failed")
	errWebNonPublic  = errors.New("web DNS returned a non-public address")
	errWebExtraction = errors.New("web page extraction failed")
)

func isWebTool(name string) bool {
	return name == aitools.WebSearchTool || name == aitools.WebFetchTool
}

func (t *tavilyClient) checkPublicDNS(ctx context.Context, host string) error {
	if t.lookup == nil {
		return errWebDNS
	}
	dnsCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	addresses, err := t.lookup(dnsCtx, "ip", host)
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil || len(addresses) == 0 {
		return errWebDNS
	}
	for _, address := range addresses {
		if !publicnet.AllowedIP(address) {
			return errWebNonPublic
		}
	}
	return nil
}

type webFetchResult struct {
	Source  WebSource `json:"source"`
	Content string    `json:"content"`
	Credits *int      `json:"credits,omitempty"`
}

func extractionURL(target string) (*url.URL, error) {
	address, err := disclosableWebURL(target)
	if err == nil {
		address.Fragment, address.RawFragment = "", ""
	}
	return address, err
}

func (t *tavilyClient) extract(ctx context.Context, key []byte, target string, address *url.URL, check func(context.Context) error) (webFetchResult, error) {
	if address == nil {
		return webFetchResult{}, errWebURL
	}
	if err := check(ctx); err != nil {
		return webFetchResult{}, err
	}
	if err := t.checkPublicDNS(ctx, address.Hostname()); err != nil {
		return webFetchResult{}, err
	}
	pageURL := address.String()
	response, err := t.post(ctx, "/extract", key, map[string]any{
		"urls": pageURL, "extract_depth": "basic", "format": "text", "timeout": 10,
		"include_usage": true,
	}, check)
	if err != nil {
		return webFetchResult{}, err
	}
	for _, item := range response.Results {
		canonical, ok := publicWebURL(item.URL)
		if !ok || canonical != pageURL {
			continue
		}
		content := webText(item.RawContent, 4000)
		if content == "" || webSecrets.MatchString(content) {
			continue
		}
		title := webText(item.Title, 180)
		if title == "" || webSecrets.MatchString(title) {
			title = webText(address.Hostname()+address.EscapedPath(), 180)
		}
		return webFetchResult{
			Source:  WebSource{Title: title, URL: target, Excerpt: webText(content, 480)},
			Content: content, Credits: response.Usage.Credits,
		}, nil
	}
	return webFetchResult{}, errWebExtraction
}

func (w webRetrieval) fetch(ctx context.Context, call aitools.Call) (aitools.Outcome, error) {
	var input struct {
		URL string `json:"url"`
	}
	if err := aitools.Decode(call.Arguments, &input); err != nil {
		return aitools.Outcome{}, err
	}
	target := strings.TrimSpace(input.URL)
	address, err := extractionURL(target)
	if err != nil {
		return aitools.Outcome{}, err
	}
	// Fragments remain local for citations and are never sent to Extract.
	if err := w.service.checkWebDisclosure(ctx, address.String(), w.history); err != nil {
		return aitools.Outcome{}, err
	}
	key, _, err := w.service.webConfig(ctx)
	defer clear(key)
	if err != nil {
		return aitools.Outcome{}, errWebUnavailable
	}
	result, err := w.service.web.extract(ctx, key, target, address, w.check)
	if err != nil {
		return aitools.Outcome{}, err
	}
	if err := w.check(ctx); err != nil {
		return aitools.Outcome{}, err
	}
	sources, err := w.publish([]WebSource{result.Source})
	if err != nil {
		return aitools.Outcome{}, err
	}
	if len(sources) == 0 {
		return aitools.Outcome{}, aitools.ErrResultTooLarge
	}
	result.Source = sources[0]
	raw, err := json.Marshal(result)
	return aitools.Outcome{Data: raw}, err
}
