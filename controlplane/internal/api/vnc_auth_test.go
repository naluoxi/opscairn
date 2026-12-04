package api

import (
	"bytes"
	"encoding/hex"
	"errors"
	"io"
	"testing"
)

func TestVNCPasswordHandshake(t *testing.T) {
	challenge, _ := hex.DecodeString("000102030405060708090a0b0c0d0e0f")
	wantResponse, _ := hex.DecodeString("b866924125c8eebb9debc1db61c538e2")
	for _, tc := range []struct {
		name, version string
		security      []byte
		selection     []byte
		result        byte
		reject        bool
	}{
		{"3.3", rfb33, []byte{0, 0, 0, 2}, nil, 0, false},
		{"3.7", rfb37, []byte{1, 2}, []byte{2}, 0, false},
		{"3.8", rfb38, []byte{2, 1, 2}, []byte{2}, 0, false},
		{"bad password", rfb38, []byte{1, 2}, []byte{2}, 1, true},
		{"no downgrade to none", rfb38, []byte{1, 1}, nil, 0, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := append([]byte{}, tc.security...)
			input = append(input, challenge...)
			input = append(input, 0, 0, 0, tc.result)
			var output bytes.Buffer
			conn := struct {
				io.Reader
				io.Writer
			}{bytes.NewReader(input), &output}
			err := authenticateVNC(conn, tc.version, []byte("password"))
			if (!tc.reject && err != nil) || (tc.reject && !errors.Is(err, errVNCAuthentication)) {
				t.Fatalf("unexpected authentication result: %v", err)
			}
			want := append([]byte(tc.version), tc.selection...)
			if tc.selection != nil || tc.version == rfb33 {
				want = append(want, wantResponse...)
			}
			if !bytes.Equal(output.Bytes(), want) {
				t.Fatal("unexpected RFB handshake")
			}
		})
	}
}
