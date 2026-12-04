package alertnotify

import (
	"bytes"
	"context"
	"crypto/tls"
	"errors"
	"net"
	"net/http"
	"strconv"
	"strings"
	"unicode"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

type deliveryResult struct {
	code       string
	httpStatus *int
	retry      bool
}

func sendWebhook(ctx context.Context, client *http.Client, dest destination, body []byte, eventID idgen.ID) deliveryResult {
	endpoint, err := normalizeEndpoint(dest.URL)
	if err != nil || client == nil || eventID <= 0 || dest.Secret == "" || len(dest.Secret) > 16*1024 || strings.TrimSpace(dest.Secret) != dest.Secret || strings.ContainsFunc(dest.Secret, unicode.IsControl) {
		return deliveryResult{code: "invalid_config"}
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return deliveryResult{code: "invalid_config"}
	}
	// Attempts belong to the persisted queue. Do not make this POST replayable
	// through net/http's request-body rewind or standard idempotency headers.
	request.GetBody = nil
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("X-OpsCairn-Token", dest.Secret)
	request.Header.Set("X-OpsCairn-Event-ID", strconv.FormatInt(int64(eventID), 10))
	response, err := client.Do(request)
	if response != nil {
		// Receiver content is neither evidence of success nor safe diagnostics.
		// Close without reading or returning any response bytes.
		_ = response.Body.Close()
	}
	if err != nil {
		var network net.Error
		if errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &network) && network.Timeout()) {
			return deliveryResult{code: "timeout", retry: true}
		}
		var certificate *tls.CertificateVerificationError
		var record tls.RecordHeaderError
		var alert tls.AlertError
		if errors.Is(err, http.ErrSchemeMismatch) || errors.As(err, &certificate) || errors.As(err, &record) || errors.As(err, &alert) {
			return deliveryResult{code: "tls_failed", retry: true}
		}
		return deliveryResult{code: "connect_failed", retry: true}
	}
	status := response.StatusCode
	result := deliveryResult{httpStatus: &status}
	switch {
	case status >= 200 && status < 300:
		result.code = "delivered"
	case status >= 300 && status < 400:
		result.code = "redirect_rejected"
	case status >= 400 && status < 500:
		result.code = "http_4xx"
		result.retry = status == http.StatusRequestTimeout || status == http.StatusTooManyRequests
	case status >= 500 && status < 600:
		result.code = "http_5xx"
		result.retry = true
	default:
		result.code = "unexpected_status"
		result.httpStatus = nil
	}
	return result
}
