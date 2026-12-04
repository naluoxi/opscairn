package api

import (
	"encoding/json"
	"reflect"
	"testing"

	"github.com/naluoxi/opscairn/controlplane/internal/aichat"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/sshaccess"
)

// TestNoBareInt64InJSON 守护 D045：出网结构体不得有裸 int64 字段。
//
// Go 的 encoding/json 没有全局序列化拦截器（不像 Jackson 的 module），
// 所以约定靠「类型 + 测试」双保险：所有 64 位整数出网必须用
// idgen.Long / idgen.ID（自带 MarshalJSON 字符串化）。
// 新增出网结构体时把它加进下面的清单。
func TestNoBareInt64InJSON(t *testing.T) {
	views := []any{
		aichat.Image{}, aichat.Segment{}, aichat.SendOptions{}, aichat.ToolView{}, aichat.Model{}, aichat.Conversation{}, aichat.Turn{}, aichat.Usage{}, aichat.Event{},
		authz.UserView{},
		authz.Grant{},
		authz.DatabaseGrant{},
		dbworkspace.Connection{},
		dbworkspace.Execution{},
		dbworkspace.Result{},
		inventory.HostView{},
		sshaccess.Connection{},
		inventory.MetricView{},
		userView{},
	}
	marshalerType := reflect.TypeOf((*json.Marshaler)(nil)).Elem()
	for _, v := range views {
		assertNoBareInt64(t, reflect.TypeOf(v), marshalerType)
	}
}

func assertNoBareInt64(t *testing.T, rt reflect.Type, marshaler reflect.Type) {
	t.Helper()
	for rt.Kind() == reflect.Pointer || rt.Kind() == reflect.Slice || rt.Kind() == reflect.Array {
		rt = rt.Elem()
	}
	if rt.Kind() != reflect.Struct {
		return
	}
	for i := 0; i < rt.NumField(); i++ {
		f := rt.Field(i)
		if f.PkgPath != "" { // 未导出字段不出网
			continue
		}
		if f.Tag.Get("json") == "-" {
			continue
		}
		ft := f.Type
		for ft.Kind() == reflect.Pointer {
			ft = ft.Elem()
		}
		// 实现了 json.Marshaler 的 int64 派生类型（idgen.Long/ID）是合规的。
		if ft.Kind() == reflect.Int64 && !ft.Implements(marshaler) {
			t.Errorf("%s.%s 是裸 int64 且会出网：请改用 idgen.Long / idgen.ID（D045）",
				rt.Name(), f.Name)
		}
		if ft.Kind() == reflect.Struct && ft != rt {
			assertNoBareInt64(t, ft, marshaler)
		}
	}
}
