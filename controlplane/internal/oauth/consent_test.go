package oauth

import (
	"net/url"
	"testing"
	"time"
)

func TestGrantCalendarYear(t *testing.T) {
	for _, pair := range [][2]string{
		{"2028-02-29T09:23:11Z", "2029-02-28T09:23:11Z"},
		{"2027-09-30T11:00:00Z", "2028-09-30T11:00:00Z"},
		{"2027-12-01T01:00:00+08:00", "2028-11-30T17:00:00Z"},
	} {
		now, err := time.Parse(time.RFC3339, pair[0])
		if err != nil || MaxGrantExpiry(now).Format(time.RFC3339) != pair[1] {
			t.Errorf("unexpected maximum expiry for %s", pair[0])
		}
	}
}

func TestClientScopeSyntax(t *testing.T) {
	for _, raw := range []string{"", "offline_access", "files.write", "unknown monitor", "shell shell", "https://example.org/custom"} {
		if !validParams(url.Values{"scope": {raw}}) {
			t.Errorf("rejected client hint %q", raw)
		}
	}
	for _, raw := range []string{" monitor", "monitor ", "monitor  web", "a\tb", "a\\b", "a\"b", "中"} {
		if validParams(url.Values{"scope": {raw}}) {
			t.Errorf("accepted malformed scope %q", raw)
		}
	}
	if validParams(url.Values{"scope": {"monitor", "shell"}}) {
		t.Fatal("accepted repeated scope parameter")
	}
}

func TestFileEditsRequireReadScope(t *testing.T) {
	svc := new(Service)
	err := svc.checkSelection(t.Context(), nil, Decision{ExpiresAt: time.Now().Add(time.Hour), AllResources: true, Scopes: []string{"files.write"}})
	if err != ErrInvalidScope {
		t.Errorf("write-only consent: got %v", err)
	}
}

func TestSSHCertificateConsentRequiresHostSelection(t *testing.T) {
	svc := new(Service)
	for _, scopes := range [][]string{{SSHCertificateScope}, {"web", SSHCertificateScope}, {"memory", SSHCertificateScope}} {
		d := Decision{ExpiresAt: time.Now().Add(time.Hour), Scopes: scopes}
		if err := svc.checkSelection(t.Context(), nil, d); err != ErrInvalid {
			t.Fatalf("no hosts selected: %v", err)
		}
		d.AllResources = true
		if err := svc.checkSelection(t.Context(), nil, d); err != nil {
			t.Fatalf("explicit host selection: %v", err)
		}
	}
}
