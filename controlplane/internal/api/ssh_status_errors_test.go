package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
)

func TestSSHStatusErrorsDoNotInventCausesOrExposeDiagnostics(t *testing.T) {
	for _, item := range []struct {
		err  error
		code string
	}{
		{authz.ErrDenied, "access_denied"},
		{context.Canceled, "cancelled"},
		{context.DeadlineExceeded, "deadline_exceeded"},
		{errors.New("password=must-not-leak"), "ssh_status_sample_failed"},
	} {
		writer := httptest.NewRecorder()
		c, _ := gin.CreateTestContext(writer)
		sshStatusError(c, 502, "ssh_status_sample_failed", "SSH 状态采集失败", item.err)
		var response map[string]string
		if json.Unmarshal(writer.Body.Bytes(), &response) != nil || writer.Code != 502 {
			t.Fatal("existing status or string error contract changed")
		}
		if response["code"] != item.code || response["error"] == "" || response["error"] == "password=must-not-leak" {
			t.Fatal("incorrect status error", response)
		}
	}
}
