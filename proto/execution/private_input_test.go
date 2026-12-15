package execution

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestPrivateInputBoundary(t *testing.T) {
	max := strings.Repeat("界", MaxPrivateFieldBytes/3) + "a"
	for _, p := range []PrivateInput{{Username: max, Password: max}, {Token: max}} {
		raw, _ := json.Marshal(p)
		if got, ok := DecodePrivateInput(raw); !ok || got != p {
			t.Fatal("boundary input changed")
		}
	}
	for _, p := range []PrivateInput{{}, {Token: "a\x00b"}, {Username: "a"}, {Password: "b"}, {Token: max + "a"}, {Username: "a", Password: "b", Token: "c"}, {Username: max + "b", Password: "a"}} {
		raw, _ := json.Marshal(p)
		if _, ok := DecodePrivateInput(raw); ok {
			t.Fatal("invalid fields accepted")
		}
	}
}
