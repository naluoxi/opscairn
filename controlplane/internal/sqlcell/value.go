// Package sqlcell bounds textual SQL results and preserves binary bytes in an
// explicitly encoded representation shared by Oracle's two driver paths.
package sqlcell

import (
	"encoding/base64"
	"strings"
	"unicode/utf8"
)

func Text(value string, limit int) (string, bool) {
	truncated := false
	if len(value) > limit {
		value = value[:limit]
		truncated = true
		for !utf8.ValidString(value) && len(value) > 0 {
			value = value[:len(value)-1]
		}
	}
	if !utf8.ValidString(value) {
		value = strings.ToValidUTF8(value, "�")
		truncated = true
		if len(value) > limit {
			value = value[:limit]
			for !utf8.ValidString(value) {
				value = value[:len(value)-1]
			}
		}
	}
	return value, truncated
}

// Binary bounds the encoded cell, cutting only complete source bytes so the
// displayed base64 always remains decodable, including a truncated value.
func Binary(value []byte, limit int) (string, bool) {
	const prefix = "base64:"
	maximum := (limit - len(prefix)) / 4 * 3
	if maximum < 0 {
		maximum = 0
	}
	truncated := len(value) > maximum
	if truncated {
		value = value[:maximum]
	}
	return prefix + base64.StdEncoding.EncodeToString(value), truncated
}
