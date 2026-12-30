package config

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// 写临时配置文件，返回其路径。
func writeConfig(t *testing.T, content string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatalf("写临时配置失败: %v", err)
	}
	return path
}

func TestLoadAppliesDefaults(t *testing.T) {
	t.Setenv("AGENT_LISTEN", "")
	if err := os.Unsetenv("AGENT_LISTEN"); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "database:\n  name: opscairn\n  user: opscairn\n")
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Server.Addr != ":8080" {
		t.Errorf("Server.Addr 默认值错误: %q", cfg.Server.Addr)
	}
	if len(cfg.Server.TrustedProxies) != 0 {
		t.Fatalf("unexpected trusted proxies by default: %v", cfg.Server.TrustedProxies)
	}
	if cfg.Agent.Listen != "127.0.0.1:9090" || cfg.Agent.TLSListen != ":9091" {
		t.Errorf("Agent 监听默认值错误: %q, %q", cfg.Agent.Listen, cfg.Agent.TLSListen)
	}
	if cfg.Server.AccessLogAll || cfg.Server.AccessLogSlowThreshold != time.Second {
		t.Errorf("访问日志默认配置错误: %+v", cfg.Server)
	}
	if cfg.Database.Port != 5432 {
		t.Errorf("Database.Port 默认值错误: %d", cfg.Database.Port)
	}
	if cfg.Database.SSLMode != "disable" {
		t.Errorf("Database.SSLMode 默认值错误: %q", cfg.Database.SSLMode)
	}
}

func TestAgentListenOverrides(t *testing.T) {
	t.Setenv("AGENT_LISTEN", "")
	if err := os.Unsetenv("AGENT_LISTEN"); err != nil {
		t.Fatal(err)
	}
	path := writeConfig(t, "database: {name: opscairn, user: opscairn}\nagent: {listen: \":9090\"}\n")
	check := func(want string) {
		t.Helper()
		cfg, _, err := LoadStartup(path, "")
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Agent.Listen != want {
			t.Fatalf("agent.listen = %q, want %q", cfg.Agent.Listen, want)
		}
	}
	check(":9090")
	t.Setenv("AGENT_LISTEN", "192.0.2.10:9090")
	check("192.0.2.10:9090")
	t.Setenv("AGENT_LISTEN", "")
	check("")
}

func TestTrustedProxyConfiguration(t *testing.T) {
	const base = "database: {name: opscairn, user: opscairn}\nserver:\n  trusted_proxies: "
	cfg, err := Load(writeConfig(t, base+`["::ffff:192.0.2.10", "198.51.100.0/24", "2001:db8::1", "2001:db8:1::/64"]`), "")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"192.0.2.10", "198.51.100.0/24", "2001:db8::1", "2001:db8:1::/64"}
	if !slices.Equal(cfg.Server.TrustedProxies, want) {
		t.Fatalf("trusted proxies = %v, want %v", cfg.Server.TrustedProxies, want)
	}

	for _, value := range []string{"", "proxy.example", "192.0.2.10:443", "192.0.2.10/33", "*", "0.0.0.0", "::", "0.0.0.0/0", "::/0", "192.0.2.10/0", "::ffff:0.0.0.0/96"} {
		path := writeConfig(t, base+fmt.Sprintf("[\"192.0.2.10\", %q]", value))
		if _, err := Load(path, ""); err == nil || !strings.Contains(err.Error(), "server.trusted_proxies[1]") {
			t.Errorf("invalid trusted proxy %q: got %v", value, err)
		}
	}
}

func TestAccessLogConfiguration(t *testing.T) {
	configPath := writeConfig(t, "database: {name: opscairn, user: opscairn}\nserver: {access_log_all: true, access_log_slow_threshold: 250ms}\n")
	dotEnvPath := writeDotEnv(t, "SERVER_ACCESS_LOG_ALL=false\nSERVER_ACCESS_LOG_SLOW_THRESHOLD=2s")
	check := func(dotEnv string, all bool, threshold time.Duration) {
		t.Helper()
		cfg, err := Load(configPath, dotEnv)
		if err != nil {
			t.Fatal(err)
		}
		if cfg.Server.AccessLogAll != all || cfg.Server.AccessLogSlowThreshold != threshold {
			t.Fatalf("访问日志配置错误: %+v", cfg.Server)
		}
	}
	check("", true, 250*time.Millisecond)
	check(dotEnvPath, false, 2*time.Second)
	t.Setenv("SERVER_ACCESS_LOG_ALL", "true")
	t.Setenv("SERVER_ACCESS_LOG_SLOW_THRESHOLD", "500ms")
	check(dotEnvPath, true, 500*time.Millisecond)
	t.Setenv("SERVER_ACCESS_LOG_SLOW_THRESHOLD", "0s")
	if _, err := Load(configPath, dotEnvPath); err == nil || !strings.Contains(err.Error(), "SERVER_ACCESS_LOG_SLOW_THRESHOLD") {
		t.Fatalf("非正数慢请求阈值未被拒绝: %v", err)
	}
}

func TestAccessLogRejectsNonpositiveYAMLThreshold(t *testing.T) {
	configPath := writeConfig(t, "database: {name: opscairn, user: opscairn}\nserver: {access_log_slow_threshold: -1s}\n")
	if _, err := Load(configPath, ""); err == nil || !strings.Contains(err.Error(), "server.access_log_slow_threshold") {
		t.Fatalf("非正数慢请求阈值未被拒绝: %v", err)
	}
}

func TestLoadSetsValuesFromFile(t *testing.T) {
	path := writeConfig(t, "server:\n  addr: \":9090\"\ndatabase:\n  name: opscairn\n  user: opscairn\n  host: db.example\n  port: 6543\n  sslmode: require\n")
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Server.Addr != ":9090" || cfg.Database.Host != "db.example" || cfg.Database.Port != 6543 || cfg.Database.SSLMode != "require" {
		t.Errorf("文件值未被应用: %+v", cfg)
	}
}

func TestLoadEnvOverridesFile(t *testing.T) {
	t.Setenv("SERVER_ADDR", ":7777")
	t.Setenv("DATABASE_NAME", "from-env")
	t.Setenv("DATABASE_PASSWORD", "s3cret")
	path := writeConfig(t, "server:\n  addr: \":9090\"\ndatabase:\n  name: from-file\n  user: opscairn\n")
	cfg, err := Load(path, "")
	if err != nil {
		t.Fatalf("Load 失败: %v", err)
	}
	if cfg.Server.Addr != ":7777" {
		t.Errorf("env 未覆盖 server.addr: %q", cfg.Server.Addr)
	}
	if cfg.Database.Name != "from-env" {
		t.Errorf("env 未覆盖 database.name: %q", cfg.Database.Name)
	}
	if cfg.Database.Password != "s3cret" {
		t.Errorf("env 未注入 database.password: %q", cfg.Database.Password)
	}
}

func TestLoadRejectsMissingRequired(t *testing.T) {
	path := writeConfig(t, "database:\n  user: opscairn\n")
	if _, err := Load(path, ""); err == nil {
		t.Fatal("缺少 database.name 时应报错")
	}
}

func TestLoadFailsOnMissingFile(t *testing.T) {
	if _, err := Load(filepath.Join(t.TempDir(), "nope.yaml"), ""); err == nil {
		t.Fatal("配置文件不存在时应报错")
	}
}

func TestDSNEscapesPassword(t *testing.T) {
	cfg := Default()
	cfg.Database.Name = "opscairn"
	cfg.Database.User = "opscairn"
	cfg.Database.Password = "p@ss:word/1"
	dsn := cfg.DSN()
	want := "postgres://opscairn:p%40ss%3Aword%2F1@127.0.0.1:5432/opscairn?sslmode=disable"
	if dsn != want {
		t.Errorf("DSN 转义错误:\n got %s\nwant %s", dsn, want)
	}
}

func TestCredentialKeyEnvironmentOnly(t *testing.T) {
	path := writeConfig(t, "database:\n  name: opscairn\n  user: opscairn\ncredentials:\n  master_key: yaml-must-not-be-used\n")
	t.Setenv("CREDENTIALS_MASTER_KEY", "process-test-key")
	cfg, err := Load(path, writeDotEnv(t, "CREDENTIALS_MASTER_KEY=dotenv-test-key"))
	if err != nil || cfg.Credentials.MasterKey != "process-test-key" {
		t.Fatal("主密钥环境覆盖失败")
	}
	t.Setenv("CREDENTIALS_MASTER_KEY", "")
	cfg, err = Load(path, "")
	if err != nil || cfg.Credentials.MasterKey != "" {
		t.Fatal("YAML 或空配置被误用为主密钥")
	}
}

func TestPersonalSpaceRequiresAuthenticatedLocalStorage(t *testing.T) {
	for name, extra := range map[string]string{
		"relative directory": "personal_space:\n  enabled: true\n  data_dir: files\n",
		"disabled auth":      "auth:\n  disabled: true\npersonal_space:\n  enabled: true\n  data_dir: /var/lib/opscairn/personal-space\n",
		"unbounded grace":    "personal_space:\n  enabled: true\n  data_dir: /var/lib/opscairn/personal-space\n  disconnect_grace_seconds: 600\n",
	} {
		t.Run(name, func(t *testing.T) {
			path := writeConfig(t, "database:\n  name: opscairn\n  user: opscairn\n"+extra)
			if _, err := Load(path, ""); err == nil {
				t.Fatal("unsafe personal-space configuration accepted")
			}
		})
	}
}

func TestShellMaxDurationConfiguration(t *testing.T) {
	if Default().AIExecution.ShellMaxDuration != 24*time.Hour {
		t.Fatal("unexpected Shell runtime default")
	}
	path := writeConfig(t, "database:\n  name: opscairn\n  user: opscairn\nai_execution:\n  shell_max_duration: 6h\n")
	cfg, err := Load(path, "")
	if err != nil || cfg.AIExecution.ShellMaxDuration != 6*time.Hour {
		t.Fatalf("YAML Shell limit not loaded: %v", err)
	}
	t.Setenv("AI_EXECUTION_SHELL_MAX_DURATION", "5s")
	cfg, err = Load(path, "")
	if err != nil || cfg.AIExecution.ShellMaxDuration != 5*time.Second {
		t.Fatalf("environment Shell limit not applied: %v", err)
	}
	for _, value := range []string{"0s", "-1s", "not-a-duration"} {
		t.Setenv("AI_EXECUTION_SHELL_MAX_DURATION", value)
		if _, err := Load(path, ""); err == nil {
			t.Fatalf("invalid Shell limit %q was accepted", value)
		}
	}
}

func TestLibraryDirectoryIsolation(t *testing.T) {
	for _, dir := range []string{"relative", "/", "/var/lib/opscairn/personal-space/users/x"} {
		cfg := Default()
		cfg.AIExecution.LibraryDir = dir
		if err := cfg.validate(); err == nil || !strings.Contains(err.Error(), "library_dir") {
			t.Fatal(dir, err)
		}
	}
}
