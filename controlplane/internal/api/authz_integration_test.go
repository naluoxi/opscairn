package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/gin-gonic/gin"
	"github.com/naluoxi/opscairn/controlplane/internal/agentapi"
	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/enrollment"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/pki"
)

type denyAll struct{}

func (denyAll) CanAccessHost(context.Context, *auth.User, idgen.ID) (bool, error) {
	return false, nil
}

func (denyAll) CanPerformHost(context.Context, *auth.User, idgen.ID, authz.Action) (bool, error) {
	return false, nil
}

// TestHostsAuthorizationFilter 验证 /hosts 真的经过 Authorizer（D046）：
// deny-all 时列表为空、allow-all 时可见——证明授权策略可替换、调用方不变。
//
//	OPSCAIRN_TEST_DSN='postgres://...' go test ./controlplane/internal/api/ -run TestHostsAuthorizationFilter -v
func TestHostsAuthorizationFilter(t *testing.T) {
	ctx := context.Background()
	db := terminalTestDB(t)

	ids, err := idgen.New(999)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := pki.LoadOrCreateCA(ctx, db)
	if err != nil {
		t.Fatalf("加载 CA 失败: %v", err)
	}
	enrollSvc := enrollment.NewService(db, time.Hour, ca, ids)
	if _, _, _, err := enrollSvc.AddHost(ctx, "authz-test"); err != nil {
		t.Fatalf("创建测试资产失败: %v", err)
	}
	t.Cleanup(func() {
		// 清掉本测试造的资产（令牌先删，避免外键约束）。
		_, _ = db.ExecContext(context.Background(),
			"DELETE FROM enrollment_tokens WHERE host_id IN (SELECT id FROM hosts WHERE name = 'authz-test')")
		_, _ = db.ExecContext(context.Background(), "DELETE FROM hosts WHERE name = 'authz-test'")
	})

	authSvc := auth.NewService(db, time.Hour, 4, ids) // 测试用低 cost，加快哈希
	inv := inventory.NewStore(db, ids)
	gin.SetMode(gin.TestMode)

	// authDisabled=true：本测试聚焦授权过滤，不重复验证会话。
	run := func(a authz.Authorizer) []map[string]any {
		srv := NewServer(inv, time.Minute, agentapi.NewHub(), authSvc, a, true, time.Hour, false)
		r := gin.New()
		srv.Register(r)
		w := httptest.NewRecorder()
		r.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/hosts", nil))
		if w.Code != http.StatusOK {
			t.Fatalf("GET /hosts 应 200，得到 %d: %s", w.Code, w.Body.String())
		}
		var out []map[string]any
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("解析响应失败: %v", err)
		}
		return out
	}

	if got := run(denyAll{}); len(got) != 0 {
		t.Errorf("deny-all 策略下应返回空列表，实际 %d 条", len(got))
	}
	if got := run(authz.AllowAll{}); len(got) == 0 {
		t.Error("allow-all 策略下应可见资产，实际为空")
	}
}
