package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

func TestAIErrorsKeepHTTPStatusAndStringError(t *testing.T) {
	for _, item := range []struct {
		err    error
		status int
		code   string
	}{
		{operation.ErrExecution, 409, "execution_invalid"},
		{operation.ErrPending, 409, "approval_required"},
		{fmt.Errorf("password=must-not-leak: %w", operation.ErrExecution), 409, "execution_invalid"},
		{aichat.ErrInvalid, 400, "invalid_arguments"},
		{fmt.Errorf("password=must-not-leak: %w", aichat.ErrRemote), 502, "model_request_failed"},
		{fmt.Errorf("password=must-not-leak: %w", aichat.ErrIncomplete), 502, "model_response_incomplete"},
		{authz.ErrDenied, 403, "access_denied"},
		{authz.ErrNotFound, 404, "not_found"},
		{errors.New("password=must-not-leak"), 500, "internal_error"},
	} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		aiError(c, item.err)
		var response map[string]string
		if json.Unmarshal(writer.Body.Bytes(), &response) != nil || writer.Code != item.status {
			t.Fatal("existing HTTP contract changed", writer.Code, writer.Body.String())
		}
		if response["code"] != item.code || response["error"] == "" || strings.Contains(response["error"], "password=must-not-leak") {
			t.Fatal("incorrect public response", response)
		}
	}
}
