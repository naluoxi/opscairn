package servertrust

import (
	"encoding/base64"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/credential"
)

func TestReviewBindingExpiryAndIntegrity(t *testing.T) {
	vault, err := credential.New(base64.StdEncoding.EncodeToString([]byte(strings.Repeat("x", 32))))
	if err != nil {
		t.Fatal(err)
	}
	review, err := Seal(vault, "ssh:1:2:3", Review{Address: "127.0.0.1", Port: 22, Previous: "a", Observed: "b", Revision: "v1"})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := Open(vault, "ssh:1:2:3", review.Token); err != nil || got.Previous != "a" || got.Observed != "b" {
		t.Fatal("valid review rejected")
	}
	for _, binding := range []string{"rdp:1:2:3", "ssh:9:2:3", "ssh:1:9:3", "ssh:1:2:9"} {
		if _, err := Open(vault, binding, review.Token); err == nil {
			t.Fatal("review accepted for a different actor, protocol or resource")
		}
	}
	if _, err := Open(vault, "ssh:1:2:3", review.Token[:len(review.Token)/2]); err == nil {
		t.Fatal("tampered review accepted")
	}
	review.Expires = time.Now().Add(-time.Second)
	review.Token = ""
	data, _ := json.Marshal(review)
	expired := base64.RawURLEncoding.EncodeToString(vault.Seal("server-trust-review:ssh:1:2:3", data))
	if _, err := Open(vault, "ssh:1:2:3", expired); err == nil {
		t.Fatal("expired review accepted")
	}
}
