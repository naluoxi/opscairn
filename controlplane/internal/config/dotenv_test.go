package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeDotEnv(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), ".env")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时 .env 失败: %v", err)
	}
	return path
}

func TestLoadDotEnvParsesFile(t *testing.T) {
	path := writeDotEnv(t, "# 注释\n\nexport DATABASE_HOST=db.example\nDATABASE_NAME=\"opscairn\"\nDATABASE_PASSWORD='p@ss word'\n")
	got, err := LoadDotEnv(path)
	if err != nil {
		t.Fatalf("LoadDotEnv 失败: %v", err)
	}
	want := map[string]string{
		"DATABASE_HOST":     "db.example",
		"DATABASE_NAME":     "opscairn",
		"DATABASE_PASSWORD": "p@ss word",
	}
	if len(got) != len(want) {
		t.Fatalf("得到 %v，期望 %v", got, want)
	}
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %q, want %q", k, got[k], v)
		}
	}
}

func TestLoadDotEnvEmptyValueSkipped(t *testing.T) {
	path := writeDotEnv(t, "DATABASE_HOST=\nDATABASE_NAME=   \n")
	got, err := LoadDotEnv(path)
	if err != nil {
		t.Fatalf("LoadDotEnv 失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("空值应视为未设置，得到 %v", got)
	}
}

func TestLoadDotEnvMissingFileIsEmpty(t *testing.T) {
	got, err := LoadDotEnv(filepath.Join(t.TempDir(), "nope.env"))
	if err != nil {
		t.Fatalf("文件不存在不应报错: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("应返回空叠加层，得到 %v", got)
	}
}

func TestLoadDotEnvEmptyPathIsEmpty(t *testing.T) {
	got, err := LoadDotEnv("")
	if err != nil || got != nil {
		t.Errorf("空路径应返回 (nil, nil)，得到 (%v, %v)", got, err)
	}
}

func TestLoadDotEnvRejectsMalformed(t *testing.T) {
	cases := map[string]string{
		"缺少等号":  "DATABASE_HOST",
		"键名非法":  "database-host=x",
		"引号不成对": "DATABASE_PASSWORD=\"abc",
	}
	for name, content := range cases {
		t.Run(name, func(t *testing.T) {
			path := writeDotEnv(t, content)
			if _, err := LoadDotEnv(path); err == nil {
				t.Errorf("内容 %q 应报错", content)
			}
		})
	}
}

func TestEnsureDotEnvCreatesTemplateWhenMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".env")
	created, err := EnsureDotEnv(path)
	if err != nil {
		t.Fatalf("EnsureDotEnv 失败: %v", err)
	}
	if !created {
		t.Fatal("文件缺失时应创建")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读创建的 .env 失败: %v", err)
	}
	for _, key := range []string{"DATABASE_HOST=", "DATABASE_NAME=", "DATABASE_USER=", "DATABASE_PASSWORD="} {
		if !strings.Contains(string(raw), key) {
			t.Errorf("模板应包含 %s", key)
		}
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatalf("Stat 失败: %v", err)
	}
	if perm := info.Mode().Perm(); perm != 0o600 {
		t.Errorf("权限应为 0600，得到 %o", perm)
	}

	// 创建出的模板必须可被 LoadDotEnv 正常解析（空值全部跳过）。
	got, err := LoadDotEnv(path)
	if err != nil {
		t.Fatalf("解析创建的模板失败: %v", err)
	}
	if len(got) != 0 {
		t.Errorf("模板不应携带非空值，得到 %v", got)
	}
}

func TestEnsureDotEnvKeepsExisting(t *testing.T) {
	path := writeDotEnv(t, "DATABASE_PASSWORD=keep-me\n")
	created, err := EnsureDotEnv(path)
	if err != nil {
		t.Fatalf("EnsureDotEnv 失败: %v", err)
	}
	if created {
		t.Fatal("文件已存在时不应创建")
	}
	got, err := LoadDotEnv(path)
	if err != nil {
		t.Fatalf("LoadDotEnv 失败: %v", err)
	}
	if got["DATABASE_PASSWORD"] != "keep-me" {
		t.Errorf("已有内容被破坏: %v", got)
	}
}

func TestEnsureDotEnvEmptyPath(t *testing.T) {
	created, err := EnsureDotEnv("")
	if err != nil || created {
		t.Errorf("空路径应返回 (false, nil)，得到 (%v, %v)", created, err)
	}
}

// TestLoadPrecedence 钉死四层优先级：
// 进程环境变量 > .env > config.yaml > 内置默认值。
func TestLoadPrecedence(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("server:\n  addr: \":9090\"\ndatabase:\n  name: from-yaml\n  user: from-yaml\n  host: yaml-host\n"), 0o600); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	dotEnvPath := writeDotEnv(t, "DATABASE_HOST=dotenv-host\nDATABASE_PASSWORD=dotenv-secret\n")

	cfg, err := Load(configPath, dotEnvPath)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Database.Host != "dotenv-host" {
		t.Errorf(".env 应覆盖 yaml 的 host: %q", cfg.Database.Host)
	}
	if cfg.Database.Password != "dotenv-secret" {
		t.Errorf(".env 应注入 password: %q", cfg.Database.Password)
	}
	if cfg.Database.Name != "from-yaml" {
		t.Errorf("未覆盖项应保留 yaml 值: %q", cfg.Database.Name)
	}

	t.Setenv("DATABASE_HOST", "process-env-host")
	cfg, err = Load(configPath, dotEnvPath)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Database.Host != "process-env-host" {
		t.Errorf("进程环境变量应覆盖 .env: %q", cfg.Database.Host)
	}
	if cfg.Database.Password != "dotenv-secret" {
		t.Errorf("未设置的进程环境变量不应清掉 .env 值: %q", cfg.Database.Password)
	}
}

func TestLoadPortOverride(t *testing.T) {
	configPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(configPath, []byte("database:\n  name: opscairn\n  user: opscairn\n  port: 5432\n"), 0o600); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	dotEnvPath := writeDotEnv(t, "DATABASE_PORT=6543\n")

	cfg, err := Load(configPath, dotEnvPath)
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Database.Port != 6543 {
		t.Errorf("DATABASE_PORT 未生效: %d", cfg.Database.Port)
	}

	badPath := writeDotEnv(t, "DATABASE_PORT=5432/postgres\n")
	if _, err := Load(configPath, badPath); err == nil {
		t.Fatal("非法端口号应报错，而不是静默回退默认值")
	}
}

func TestDotEnvErrorsDoNotExposeCredentialKey(t *testing.T) {
	const secret = "synthetic-sensitive-key-value"
	for _, content := range []string{
		"CREDENTIALS_MASTER_KEY=\"" + secret,
		"CREDENTIALS_MASTER_KEY " + secret,
		"invalid-" + secret + "=value",
	} {
		_, err := LoadDotEnv(writeDotEnv(t, content))
		if err == nil || strings.Contains(err.Error(), secret) {
			t.Fatal("环境文件错误包含秘密或未拒绝非法配置")
		}
	}
}
