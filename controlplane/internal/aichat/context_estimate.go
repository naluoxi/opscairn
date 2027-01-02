package aichat

import (
	"encoding/base64"
	"encoding/json"
	"image"
	"strings"
)

// Estimate unmeasured text in UTF-8 bytes, including streamed fragments.
func textCost(text string) int { return (len(text) + 3) / 4 }

func itemCost(items []json.RawMessage) int {
	count := 0
	for _, item := range items {
		count += textCost(string(item))
	}
	return count
}

// Before provider measurement, approximate vision patches, not base64 bytes.
// The endpoint may resize or tokenize differently. Keep the UI fallback in sync.
func imageCost(model Model, images []Image) int {
	total := 0
	for _, img := range images {
		w, h := 0, 0
		if img.MediaType == "image/webp" {
			raw, _ := base64.StdEncoding.DecodeString(img.Data)
			if len(raw) >= 30 {
				w, h = webpDimensions(raw)
			}
		} else if cfg, _, err := image.DecodeConfig(base64.NewDecoder(base64.StdEncoding, strings.NewReader(img.Data))); err == nil {
			w, h = cfg.Width, cfg.Height
		}
		total += visionEstimate(model, w, h)
	}
	return total
}

func visionEstimate(model Model, w, h int) int {
	if w <= 0 || h <= 0 {
		return 2048
	}
	if model.Protocol == "anthropic" {
		return min(4096, (w*h+749)/750+16)
	}
	patches := ((w + 31) / 32) * ((h + 31) / 32)
	// Astra auto detail retains original dimensions. Include the observed
	// per-image framing cost in the request estimate.
	if strings.HasPrefix(model.Model, "gpt-6") && strings.HasSuffix(model.Model, "-astra") {
		return 14 + (patches*6+4)/5
	}
	return 64 + min(8192, (patches*3+1)/2)
}
