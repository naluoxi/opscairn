package oauth

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"io"
	"net/http"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/iconcache"
)

func TestLogoConversion(t *testing.T) {
	encode := func(w, h int) []byte {
		img := image.NewNRGBA(image.Rect(0, 0, w, h))
		img.Set(0, 0, color.NRGBA{R: 255, A: 255})
		var b bytes.Buffer
		if err := png.Encode(&b, img); err != nil {
			t.Fatal(err)
		}
		return b.Bytes()
	}
	convert := func(data []byte, typ string, status int) []byte {
		return logoPNG(&http.Response{StatusCode: status, Header: http.Header{"Content-Type": {typ}}, Body: io.NopCloser(bytes.NewReader(data)), ContentLength: -1})
	}
	for _, tc := range []struct{ w, h, outW, outH int }{{512, 512, 96, 96}, {540, 270, 96, 48}, {24, 32, 24, 32}, {1, 2048, 1, 96}} {
		raw := append(encode(tc.w, tc.h), []byte("extraneous data")...)
		stored := convert(raw, "image/png", 200)
		img, err := png.Decode(bytes.NewReader(stored))
		if err != nil || img.Bounds().Dx() != tc.outW || img.Bounds().Dy() != tc.outH || bytes.Contains(stored, []byte("extraneous data")) {
			t.Errorf("unexpected converted logo for %dx%d", tc.w, tc.h)
		}
	}
	small := encode(16, 16)
	for _, tc := range []struct {
		data   []byte
		typ    string
		status int
	}{
		{small, "image/jpeg", 200}, {small, "image/png", 302}, {small, "text/html", 200}, {small[:30], "image/png", 200}, {[]byte("<svg/>"), "image/svg+xml", 200},
		{encode(2049, 1), "image/png", 200}, {append(small, make([]byte, 1<<20)...), "image/png", 200},
	} {
		if convert(tc.data, tc.typ, tc.status) != nil {
			t.Error("accepted invalid client logo")
		}
	}
}

// Consent and existing grants use the same cache key. Registered clients
// without a metadata URL must never trigger a fetch.
func TestClientLogoCache(t *testing.T) {
	ctx := t.Context()
	calls := 0
	s := &Service{logos: iconcache.New(ctx, 1024, iconcache.FetchLimit, func(_ context.Context, id string) []byte {
		calls++
		return []byte(id)
	})}
	if s.clientLogo(ctx, "mcp_test") != nil {
		t.Fatal("unexpected logo for a dynamic registration")
	}
	const id = "https://example.org/client.json"
	for _, client := range []string{id, id, "https://example.org/other.json", id} {
		if string(s.clientLogo(ctx, client)) != client {
			t.Fatal("logo cache mixed up clients")
		}
	}
	if calls != 2 {
		t.Fatalf("expected one fetch per metadata URL, got %d", calls)
	}
}
