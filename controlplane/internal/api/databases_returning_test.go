package api

import (
	"encoding/json"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
)

func TestReturningRejectionHasExplicitPublicError(t *testing.T) {
	response := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(response)
	databaseError(ctx, dbworkspace.ErrSQLReturningUnsupported)
	var body map[string]string
	if response.Code != 400 || json.Unmarshal(response.Body.Bytes(), &body) != nil || body["code"] != "sql_returning_unsupported" || body["error"] != dbworkspace.ErrSQLReturningUnsupported.Error() {
		t.Fatal("RETURNING rejection lost its public unsupported/no-dispatch message")
	}
}
