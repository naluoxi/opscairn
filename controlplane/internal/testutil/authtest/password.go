package authtest

import (
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

// PasswordResetTicket signs in the fixture administrator and confirms a single
// reset with their actual password through the normal step-up service.
func PasswordResetTicket(t *testing.T, service *auth.Service, admin *auth.User, password string, target idgen.ID, replacement string) (session, ticket string) {
	t.Helper()
	_, session, err := service.Authenticate(t.Context(), admin.Username, password)
	if err != nil {
		t.Fatal(err)
	}
	scope := auth.PasswordResetScope(session, target, replacement)
	ticket, err = service.VerifyStepUp(t.Context(), admin.ID, session, scope, auth.Reauthentication{Password: password})
	if err != nil {
		t.Fatal(err)
	}
	return session, ticket
}
