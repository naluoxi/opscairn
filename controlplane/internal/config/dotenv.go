package config

import (
	"fmt"
	"os"
	"strings"
)

// dotEnvTemplate 是 .env 缺失时自动创建的模板内容。
// 仓库根的 .env 是它的开发期实例；调整模板时注意同步。
const dotEnvTemplate = `# OpsCairn 本地秘密文件 —— 已被 .gitignore 排除，严禁提交。
#
# 放置规则：与控制端 / Agent 启动时的工作目录一致；开发期为仓库根
# （make run 从根启动，读 ./.env）。容器与 systemd 场景直接给进程
# 环境变量，不需要这个文件。
#
# 优先级：进程环境变量 > 本文件 > config.yaml > 内置默认值。
# 留空 = 不覆盖，回落到 config.yaml 的值。

# 项目专用 PostgreSQL（owner）
# HOST 只填 IP 或域名；端口、库名、账号、密码分开填。
# 留空 = 不覆盖，回落到 config.yaml 的值。
DATABASE_HOST=
DATABASE_PORT=
DATABASE_NAME=
DATABASE_USER=
DATABASE_PASSWORD=

# SSH 凭据主密钥：controlplane credential-key 生成，需独立安全备份。
# 留空时不启用 SSH 凭据保存与连接；不要与数据库备份放在一起。
CREDENTIALS_MASTER_KEY=
# AI_EXECUTION_SHELL_MAX_DURATION=24h

# 开发免除认证：true 时所有请求以 dev 身份放行（严禁生产开启）。
# 留空 = 不覆盖（默认 false）。
AUTH_DISABLED=

# 登录安全配置：RP ID 为面板完整域名。
AUTH_COOKIE_SECURE=
AUTH_PASSKEY_ENABLED=
AUTH_PASSKEY_RP_ID=
AUTH_PASSKEY_ORIGINS=
AUTH_GITHUB_ENABLED=
AUTH_GITHUB_CLIENT_ID=
AUTH_GITHUB_CLIENT_SECRET=
AUTH_GITHUB_CALLBACK_URL=
`

// EnsureDotEnv 在 path 缺失时创建模板文件，返回是否发生了创建。
// 已存在则原样保留——里面可能有秘密，绝不覆盖。path 为空表示跳过。
// 启动时先调用它，保证任何环境下首次运行都有明确的填秘密入口。
func EnsureDotEnv(path string) (bool, error) {
	if path == "" {
		return false, nil
	}
	if _, err := os.Stat(path); err == nil {
		return false, nil
	} else if !os.IsNotExist(err) {
		return false, fmt.Errorf("check environment file %s: %w", path, err)
	}
	if err := os.WriteFile(path, []byte(dotEnvTemplate), 0o600); err != nil {
		return false, fmt.Errorf("create environment file %s: %w", path, err)
	}
	return true, nil
}

// LoadDotEnv 解析 .env 文件，返回非空键值组成的叠加层。
//
// 只支持本项目约定的小子集，刻意不做的事：
//   - 不支持变量展开（${OTHER}）：避免隐式魔法，值就是字面量；
//   - 空值（KEY=）视为未设置，不覆盖下层配置——模板预置空键时，
//     用户只填需要的项即可；
//   - 文件不存在不是错误：返回空叠加层，秘密可以只来自进程环境变量。
//
// 行格式：`KEY=value`，`#` 开头为注释，空行忽略，`export ` 前缀可选，
// value 可带成对的单引号或双引号。key 不是合法标识符、行缺少 `=`、
// 引号不成对都视为致命错误——配置写错时宁可不启动，也不带着猜测跑
// （与 MyBlogs 的 fail-fast 一致）。
func LoadDotEnv(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, fmt.Errorf("read environment file %s: %w", path, err)
	}

	out := map[string]string{}
	for i, line := range strings.Split(string(raw), "\n") {
		lineNo := i + 1
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		line = strings.TrimPrefix(line, "export ")

		key, value, ok := strings.Cut(line, "=")
		if !ok {
			return nil, fmt.Errorf("environment file %s, line %d: missing '='", path, lineNo)
		}
		key = strings.TrimSpace(key)
		if !isEnvKey(key) {
			return nil, fmt.Errorf("environment file %s, line %d: invalid key", path, lineNo)
		}

		value = strings.TrimSpace(value)
		value, err := unquote(value)
		if err != nil {
			return nil, fmt.Errorf("environment file %s, line %d: %w", path, lineNo, err)
		}
		if value == "" {
			continue
		}
		out[key] = value
	}
	return out, nil
}

func isEnvKey(key string) bool {
	if key == "" {
		return false
	}
	for i, r := range key {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r == '_':
		case r >= '0' && r <= '9' && i > 0:
		default:
			return false
		}
	}
	return true
}

// unquote 去掉成对的单引号或双引号；以引号开头但不闭合时报错，
// 不猜用户意图。不以引号开头的值按字面量返回。
func unquote(s string) (string, error) {
	if len(s) < 2 {
		return s, nil
	}
	first := s[0]
	if first != '\'' && first != '"' {
		return s, nil
	}
	if s[len(s)-1] != first {
		return "", fmt.Errorf("unmatched quotation mark")
	}
	return s[1 : len(s)-1], nil
}
