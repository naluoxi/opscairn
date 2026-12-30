// Package config 汇总控制端运行期配置。
//
// 优先级（与 MyBlogs 的规则一致）：进程环境变量 > config.yaml > 内置默认值。
// 秘密（数据库密码等）只从环境变量读取，不写进提交的配置模板。
package config

import (
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

// Config 是控制端全部运行期配置。
type Config struct {
	Server        Server        `yaml:"server"`
	Database      Database      `yaml:"database"`
	Agent         Agent         `yaml:"agent"`
	Enrollment    Enrollment    `yaml:"enrollment"`
	Auth          Auth          `yaml:"auth"`
	Credentials   Credentials   `yaml:"credentials"`
	PersonalSpace PersonalSpace `yaml:"personal_space"`
	RDP           RDP           `yaml:"rdp"`
	Workspace     Workspace     `yaml:"workspace"`
	AIExecution   AIExecution   `yaml:"ai_execution"`
}

const DefaultShellMaxDuration = 24 * time.Hour

type AIExecution struct {
	LibraryDir       string        `yaml:"library_dir"`
	ShellMaxDuration time.Duration `yaml:"shell_max_duration"`
}

// Workspace stores verified database driver packages in the management data
// volume. An empty path disables downloading; no startup network side effect.
type Workspace struct {
	DataDir       string `yaml:"data_dir"`
	JDBCWorkerJar string `yaml:"jdbc_worker_jar"`
	Java          string `yaml:"java"`
}

// RDP enables the guacd bundled with Panel.
type RDP struct {
	Enabled bool `yaml:"enabled"`
}

// PersonalSpace stores files on the Panel data volume.
type PersonalSpace struct {
	Enabled                bool   `yaml:"enabled"`
	DataDir                string `yaml:"data_dir"`
	DefaultCapacityBytes   int64  `yaml:"default_capacity_bytes"`
	DisconnectGraceSeconds int    `yaml:"disconnect_grace_seconds"`
}

// Credentials 的主密钥仅经环境变量或 .env 注入，禁止 YAML 解析。
type Credentials struct {
	MasterKey string `yaml:"-"`
}

// Server 是 HTTP 监听配置。
type Server struct {
	Addr string `yaml:"addr"`
	// NodeID 是雪花 ID 的节点号（0–1023）：多实例部署必须各不相同，
	// 否则同一毫秒内可能撞 ID（D044）。
	NodeID                 int           `yaml:"node_id"`
	TrustedProxies         []string      `yaml:"trusted_proxies"`
	AccessLogAll           bool          `yaml:"access_log_all"`
	AccessLogSlowThreshold time.Duration `yaml:"access_log_slow_threshold"`
}

// Agent 是 Agent 接入（gRPC）配置。
type Agent struct {
	Listen                 string   `yaml:"listen"`     // 明文监听（仅开发）
	TLSListen              string   `yaml:"tls_listen"` // mTLS 监听；空串=不启用
	TLSSANs                []string `yaml:"tls_sans"`   // 服务器证书 SAN（接入地址，IP 或域名）
	OnlineThresholdSeconds int      `yaml:"online_threshold_seconds"`
}

// Enrollment 是注册流参数。
type Enrollment struct {
	TokenTTLHours int    `yaml:"token_ttl_hours"`
	PublicURL     string `yaml:"public_url"`
	AgentEndpoint string `yaml:"agent_endpoint"`
	ArtifactsDir  string `yaml:"artifacts_dir"`
}

// Auth 是用户体系与会话参数（Phase 2，D024）。
type Auth struct {
	SessionTTLHours int  `yaml:"session_ttl_hours"`
	BcryptCost      int  `yaml:"bcrypt_cost"`
	CookieSecure    bool `yaml:"cookie_secure"` // HTTPS 部署必须 true；本地 http 开发 false
	// Disabled 是开发豁免开关：true 时所有请求以 dev 身份放行，
	// 不做任何认证。仅限本地开发，生产严禁开启（启动时会显著告警）。
	Disabled    bool    `yaml:"disabled"`
	Passkey     Passkey `yaml:"passkey"`
	GitHub      GitHub  `yaml:"github"`
	passkeyYAML yaml.Node
	githubYAML  yaml.Node
}

// Database 是 PostgreSQL 连接配置。Password 刻意不参与 YAML 解析。
type Database struct {
	Host     string `yaml:"host"`
	Port     int    `yaml:"port"`
	Name     string `yaml:"name"`
	User     string `yaml:"user"`
	Password string `yaml:"-"`
	SSLMode  string `yaml:"sslmode"`
}

// Default 返回内置默认值，先于配置文件生效。
func Default() Config {
	return Config{
		AIExecution:   AIExecution{LibraryDir: "/var/lib/opscairn/ai-library", ShellMaxDuration: DefaultShellMaxDuration},
		PersonalSpace: PersonalSpace{DataDir: "/var/lib/opscairn/personal-space", DefaultCapacityBytes: 10 << 30, DisconnectGraceSeconds: 60},
		Server:        Server{Addr: ":8080", NodeID: 1, AccessLogSlowThreshold: time.Second},
		Agent: Agent{
			Listen:                 "127.0.0.1:9090",
			TLSListen:              ":9091",
			TLSSANs:                []string{"localhost", "127.0.0.1"},
			OnlineThresholdSeconds: 30,
		},
		Enrollment: Enrollment{TokenTTLHours: 24},
		Auth: Auth{
			SessionTTLHours: 72,
			BcryptCost:      12,
			CookieSecure:    false,
			Disabled:        false,
		},
		Database: Database{
			Host:    "127.0.0.1",
			Port:    5432,
			SSLMode: "disable",
		},
	}
}

// Load 读取 configPath 指向的 YAML 文件与 dotEnvPath 指向的 .env 秘密
// 文件，叠加进程环境变量，并做必填校验。
//
// 优先级（自高到低）：进程环境变量 > .env > config.yaml > 内置默认值。
// dotEnvPath 传空字符串表示没有 .env 文件（容器 / systemd 场景直接给
// 进程环境变量）。config.yaml 不存在是致命错误：宁可不启动，也不带着
// 一半默认值跑；.env 不存在则静默跳过——它允许只携带部分覆盖。
func Load(configPath, dotEnvPath string) (*Config, error) {
	cfg, legacy, err := LoadStartup(configPath, dotEnvPath)
	if err != nil {
		return nil, err
	}
	cfg.Auth, err = legacy()
	if err != nil {
		return nil, err
	}
	if err := cfg.Auth.ValidateExternalLogin(); err != nil {
		return nil, err
	}
	return cfg, nil
}

// LoadStartup separates startup settings from the legacy external-login
// source. The Panel reads that source only when no database settings exist.
func LoadStartup(configPath, dotEnvPath string) (*Config, func() (Auth, error), error) {
	cfg := Default()

	raw, err := os.ReadFile(configPath)
	if err != nil {
		return nil, nil, fmt.Errorf("read configuration file %s: %w", configPath, err)
	}
	if err := yaml.Unmarshal(raw, &cfg); err != nil {
		return nil, nil, fmt.Errorf("parse configuration file %s: %w", configPath, err)
	}

	dotEnv, err := LoadDotEnv(dotEnvPath)
	if err != nil {
		return nil, nil, err
	}

	if err := cfg.applyEnv(dotEnv); err != nil {
		return nil, nil, err
	}

	if err := cfg.validate(); err != nil {
		return nil, nil, err
	}
	startupAuth := cfg.Auth
	cfg.Auth.passkeyYAML, cfg.Auth.githubYAML = yaml.Node{}, yaml.Node{}
	return &cfg, func() (Auth, error) { return startupAuth.legacyExternalLogin(dotEnv) }, nil
}

// applyEnv 应用覆盖层：进程环境变量优先，未设置时回落到 dotEnv。
// 键名取 YAML 路径的大写形式（server.addr → SERVER_ADDR），不带前缀。
// 端口单独处理：非数字必须报错，而不是静默回退默认值——
// 把 "5432/postgres" 这类笔误静默忽略，会用错端口连错库。
func (c *Config) applyEnv(dotEnv map[string]string) error {
	resolve := func(key string) (string, bool) {
		if v, ok := os.LookupEnv(key); ok {
			return v, true
		}
		v, ok := dotEnv[key]
		return v, ok
	}
	setStr := func(key string, set func(string)) {
		if v, ok := resolve(key); ok {
			set(v)
		}
	}
	setStr("SERVER_ADDR", func(v string) { c.Server.Addr = v })
	if v, ok := resolve("SERVER_ACCESS_LOG_ALL"); ok {
		all, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("SERVER_ACCESS_LOG_ALL must be a boolean")
		}
		c.Server.AccessLogAll = all
	}
	if v, ok := resolve("SERVER_ACCESS_LOG_SLOW_THRESHOLD"); ok {
		threshold, err := time.ParseDuration(v)
		if err != nil || threshold <= 0 {
			return fmt.Errorf("SERVER_ACCESS_LOG_SLOW_THRESHOLD must be a positive duration such as 1s or 250ms")
		}
		c.Server.AccessLogSlowThreshold = threshold
	}
	if value, ok := resolve("AI_EXECUTION_SHELL_MAX_DURATION"); ok {
		duration, err := time.ParseDuration(value)
		if err != nil || duration <= 0 {
			return fmt.Errorf("AI_EXECUTION_SHELL_MAX_DURATION must be a positive duration such as 24h")
		}
		c.AIExecution.ShellMaxDuration = duration
	}
	setStr("AI_LIBRARY_DIR", func(v string) { c.AIExecution.LibraryDir = v })
	setStr("WORKSPACE_DATA_DIR", func(v string) { c.Workspace.DataDir = v })
	setStr("WORKSPACE_JDBC_WORKER_JAR", func(v string) { c.Workspace.JDBCWorkerJar = v })
	setStr("WORKSPACE_JAVA", func(v string) { c.Workspace.Java = v })
	setStr("AGENT_LISTEN", func(v string) { c.Agent.Listen = v })
	setStr("ENROLLMENT_PUBLIC_URL", func(v string) { c.Enrollment.PublicURL = v })
	setStr("ENROLLMENT_AGENT_ENDPOINT", func(v string) { c.Enrollment.AgentEndpoint = v })
	setStr("ENROLLMENT_ARTIFACTS_DIR", func(v string) { c.Enrollment.ArtifactsDir = v })
	setStr("DATABASE_HOST", func(v string) { c.Database.Host = v })
	setStr("DATABASE_NAME", func(v string) { c.Database.Name = v })
	setStr("DATABASE_USER", func(v string) { c.Database.User = v })
	setStr("DATABASE_PASSWORD", func(v string) { c.Database.Password = v })
	setStr("CREDENTIALS_MASTER_KEY", func(v string) { c.Credentials.MasterKey = v })
	if v, ok := resolve("AUTH_COOKIE_SECURE"); ok {
		secure, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("AUTH_COOKIE_SECURE must be a boolean")
		}
		c.Auth.CookieSecure = secure
	}
	if v, ok := resolve("RDP_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("RDP_ENABLED must be a boolean")
		}
		c.RDP.Enabled = enabled
	}
	setStr("PERSONAL_SPACE_DATA_DIR", func(v string) { c.PersonalSpace.DataDir = v })
	if v, ok := resolve("PERSONAL_SPACE_ENABLED"); ok {
		enabled, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("PERSONAL_SPACE_ENABLED must be a boolean")
		}
		c.PersonalSpace.Enabled = enabled
	}
	if v, ok := resolve("PERSONAL_SPACE_DEFAULT_CAPACITY_BYTES"); ok {
		capacity, err := strconv.ParseInt(v, 10, 64)
		if err != nil {
			return fmt.Errorf("PERSONAL_SPACE_DEFAULT_CAPACITY_BYTES must be an integer number of bytes")
		}
		c.PersonalSpace.DefaultCapacityBytes = capacity
	}
	if v, ok := resolve("PERSONAL_SPACE_DISCONNECT_GRACE_SECONDS"); ok {
		seconds, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("PERSONAL_SPACE_DISCONNECT_GRACE_SECONDS must be an integer number of seconds")
		}
		c.PersonalSpace.DisconnectGraceSeconds = seconds
	}

	if v, ok := resolve("ENROLLMENT_TOKEN_TTL_HOURS"); ok {
		hours, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid ENROLLMENT_TOKEN_TTL_HOURS value: %q", v)
		}
		c.Enrollment.TokenTTLHours = hours
	}

	if v, ok := resolve("AUTH_DISABLED"); ok {
		disabled, err := strconv.ParseBool(v)
		if err != nil {
			return fmt.Errorf("invalid boolean for AUTH_DISABLED: %q", v)
		}
		c.Auth.Disabled = disabled
	}

	if v, ok := resolve("SERVER_NODE_ID"); ok {
		node, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid integer for SERVER_NODE_ID: %q", v)
		}
		c.Server.NodeID = node
	}

	if v, ok := resolve("DATABASE_PORT"); ok {
		port, err := strconv.Atoi(v)
		if err != nil {
			return fmt.Errorf("invalid port number for DATABASE_PORT: %q", v)
		}
		c.Database.Port = port
	}
	return nil
}

func (c *Config) validate() error {
	if c.AIExecution.ShellMaxDuration <= 0 {
		return fmt.Errorf("ai_execution.shell_max_duration must be a positive duration")
	}
	if c.Server.AccessLogSlowThreshold <= 0 {
		return fmt.Errorf("server.access_log_slow_threshold must be a positive duration such as 1s or 250ms")
	}
	for i, proxy := range c.Server.TrustedProxies {
		if ip := net.ParseIP(proxy); ip != nil && !ip.IsUnspecified() {
			c.Server.TrustedProxies[i] = ip.String()
			continue
		}
		if _, network, err := net.ParseCIDR(proxy); err == nil {
			// Canonical form also catches an IPv4 /0 written as an IPv4-mapped IPv6 prefix.
			cidr := network.String()
			if !strings.HasSuffix(cidr, "/0") {
				c.Server.TrustedProxies[i] = cidr
				continue
			}
		}
		return fmt.Errorf("server.trusted_proxies[%d]: %q must be a proxy IP address or CIDR (wildcards are not allowed)", i, proxy)
	}
	c.AIExecution.LibraryDir = filepath.Clean(c.AIExecution.LibraryDir)
	if c.AIExecution.LibraryDir == string(filepath.Separator) || !filepath.IsAbs(c.AIExecution.LibraryDir) {
		return fmt.Errorf("ai_execution.library_dir must be absolute")
	}
	if rel, err := filepath.Rel(c.PersonalSpace.DataDir, c.AIExecution.LibraryDir); err == nil && filepath.IsLocal(rel) {
		return fmt.Errorf("ai_execution.library_dir must be outside personal_space.data_dir")
	}
	if c.Workspace.DataDir != "" && !filepath.IsAbs(c.Workspace.DataDir) {
		return fmt.Errorf("workspace.data_dir must be an absolute path")
	}
	if c.Workspace.JDBCWorkerJar != "" && (!filepath.IsAbs(c.Workspace.JDBCWorkerJar) || c.Workspace.DataDir == "") {
		return fmt.Errorf("workspace.jdbc_worker_jar requires an absolute path and workspace.data_dir")
	}
	if c.PersonalSpace.Enabled {
		if !filepath.IsAbs(c.PersonalSpace.DataDir) {
			return fmt.Errorf("personal_space.data_dir must be an absolute path")
		}
		if c.Auth.Disabled {
			return fmt.Errorf("personal space requires user authentication")
		}
		if c.PersonalSpace.DefaultCapacityBytes < 256<<20 || c.PersonalSpace.DefaultCapacityBytes > 16<<40 {
			return fmt.Errorf("default personal space capacity must be between 256 MiB and 16 TiB")
		}
		if c.PersonalSpace.DisconnectGraceSeconds < 0 || c.PersonalSpace.DisconnectGraceSeconds > 300 {
			return fmt.Errorf("personal space disconnect grace period must be between 0 and 300 seconds")
		}
	}
	var missing []string
	if c.Database.Name == "" {
		missing = append(missing, "database.name")
	}
	if c.Database.User == "" {
		missing = append(missing, "database.user")
	}
	if len(missing) > 0 {
		return fmt.Errorf("missing required configuration fields: %s", strings.Join(missing, ", "))
	}
	if c.Auth.BcryptCost < 4 || c.Auth.BcryptCost > 31 {
		return fmt.Errorf("auth.bcrypt_cost must be between 4 and 31, got %d", c.Auth.BcryptCost)
	}
	if c.Enrollment.PublicURL != "" {
		u, err := ParseInstallationWebURL(c.Enrollment.PublicURL)
		if err != nil {
			return fmt.Errorf("enrollment.public_url must be an absolute HTTP or HTTPS URL without credentials, a query or a fragment")
		}
		c.Enrollment.PublicURL = u.String()
	}
	if c.Enrollment.PublicURL != "" || c.Enrollment.AgentEndpoint != "" || c.Enrollment.ArtifactsDir != "" {
		if c.Enrollment.ArtifactsDir == "" {
			root := c.Workspace.DataDir
			if root == "" {
				root = "/var/lib/opscairn"
			}
			c.Enrollment.ArtifactsDir = filepath.Join(root, "cache", "agents")
		}
		if c.Enrollment.ArtifactsDir != "" && !filepath.IsAbs(c.Enrollment.ArtifactsDir) {
			return fmt.Errorf("enrollment.artifacts_dir must be an absolute directory path")
		}
	}
	return nil
}

// ParseInstallationWebURL validates both explicit download URLs and candidate page origins.
func ParseInstallationWebURL(raw string) (*url.URL, error) {
	u, err := url.Parse(raw)
	if err == nil && len(raw) <= 2048 && (u.Scheme == "http" || u.Scheme == "https") && u.User == nil &&
		!u.ForceQuery && u.RawQuery == "" && !strings.ContainsAny(raw, "\\#") {
		host := u.Hostname()
		switch port := u.Port(); {
		case port != "" && validInstallationPort(port) && validInstallationHost(host) && u.Host == net.JoinHostPort(host, port):
			return u, nil
		case port == "" && validInstallationHost(host) && (u.Host == host || strings.Contains(host, ":") && u.Host == "["+host+"]"):
			return u, nil
		}
	}
	return nil, fmt.Errorf("无效的 Panel Web 地址")
}

func validInstallationPort(port string) bool {
	number, err := strconv.Atoi(port)
	return err == nil && number > 0 && number <= 65535 && strconv.Itoa(number) == port
}

func validInstallationHost(host string) bool {
	return net.ParseIP(host) != nil || authenticationHostname(strings.ToLower(host))
}

// ValidateAgentEndpoint checks the explicit address before an installation token is issued.
func (e Enrollment) ValidateAgentEndpoint() error {
	host, port, err := net.SplitHostPort(e.AgentEndpoint)
	if err != nil || !validInstallationPort(port) {
		return fmt.Errorf("请将 enrollment.agent_endpoint 配置为 Agent gRPC/TLS 的 host:port")
	}
	if !validInstallationHost(host) || e.AgentEndpoint != net.JoinHostPort(host, port) {
		return fmt.Errorf("enrollment.agent_endpoint 的主机名无效，请填写 Agent gRPC/TLS 的 host:port")
	}
	return nil
}

// DSN 组装 PostgreSQL 连接串。密码只经此函数进入驱动，不进日志。
func (c *Config) DSN() string {
	u := &url.URL{
		Scheme: "postgres",
		User:   url.UserPassword(c.Database.User, c.Database.Password),
		Host:   fmt.Sprintf("%s:%d", c.Database.Host, c.Database.Port),
		Path:   "/" + c.Database.Name,
	}
	q := u.Query()
	q.Set("sslmode", c.Database.SSLMode)
	u.RawQuery = q.Encode()
	return u.String()
}
