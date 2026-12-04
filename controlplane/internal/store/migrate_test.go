package store

import (
	"fmt"
	"strings"
	"testing"
	"testing/fstest"
)

func TestLoadMigrationsOrdersByName(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/002_add_index.sql":  {Data: []byte("CREATE INDEX IF NOT EXISTS idx ON users (username);")},
		"migrations/000_base.sql":       {Data: []byte("CREATE TABLE IF NOT EXISTS users (id BIGINT PRIMARY KEY);")},
		"migrations/001_add_column.sql": {Data: []byte("ALTER TABLE users ADD COLUMN IF NOT EXISTS nickname TEXT;")},
		"migrations/README.md":          {Data: []byte("不是迁移，应被忽略且不告警")},
		"migrations/003-bad-name.sql":   {Data: []byte("SELECT 1;")},
	}
	var warnings []string
	logf := func(format string, args ...any) {
		warnings = append(warnings, fmt.Sprintf(format, args...))
	}

	all, err := loadMigrations(fsys, logf)
	if err != nil {
		t.Fatalf("loadMigrations 失败: %v", err)
	}
	if len(all) != 3 {
		t.Fatalf("应加载 3 条迁移，得到 %d 条", len(all))
	}
	if all[0].name != "000_base" || all[1].name != "001_add_column" || all[2].name != "002_add_index" {
		t.Errorf("顺序错误: %s, %s, %s", all[0].name, all[1].name, all[2].name)
	}
	if len(warnings) != 1 || !strings.Contains(warnings[0], "003-bad-name.sql") {
		t.Errorf("命名不合规的 .sql 应告警一次，得到 %v", warnings)
	}
}

func TestLoadMigrationsRejectsDuplicateVersion(t *testing.T) {
	fsys := fstest.MapFS{
		"migrations/001_a.sql": {Data: []byte("SELECT 1;")},
		"migrations/001_b.sql": {Data: []byte("SELECT 2;")},
	}
	if _, err := loadMigrations(fsys, func(string, ...any) {}); err == nil {
		t.Fatal("版本号重复应报错")
	}
}

func TestParseIgnoreError(t *testing.T) {
	cases := []struct {
		name string
		sql  string
		want string
	}{
		{
			name: "头部注释块中的声明",
			sql:  "-- ignore-error: column \"x\" of relation \"users\" does not exist\n-- 其他注释\nDROP COLUMN x;",
			want: "column \"x\" of relation \"users\" does not exist",
		},
		{
			name: "第一条语句之后的注释不算",
			sql:  "SELECT 1;\n-- ignore-error: whatever",
			want: "",
		},
		{
			name: "没有声明",
			sql:  "-- 普通注释\nSELECT 1;",
			want: "",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := parseIgnoreError(c.sql); got != c.want {
				t.Errorf("parseIgnoreError = %q, want %q", got, c.want)
			}
		})
	}
}
