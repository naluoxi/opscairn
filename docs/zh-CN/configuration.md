# 配置

[文档](README.md) · [English](../configuration.md)

Panel 读取 `/etc/opscairn/config.yaml`，Compose 文件将部署目录中的 `config.yaml` 以只读方式挂载到该路径。多数配置项也可以通过环境变量设置，环境变量的优先级高于配置文件。密钥只能通过环境变量提供。全部配置项见 [config.example.yaml](../../config.example.yaml)。

## 密钥

| 变量 | 说明 |
| --- | --- |
| `DATABASE_PASSWORD` | Panel 的 PostgreSQL 账号密码 |
| `CREDENTIALS_MASTER_KEY` | 随机生成的 32 字节密钥，经 Base64 编码，可通过 `openssl rand -base64 32` 生成。用于加密 Panel 保存的全部机密：SSH、数据库和远程桌面的密码，模型及其他服务的 API Key，代理密码，Webhook 令牌，TOTP 密钥和 AI 对话记录。缺少原密钥时，这些数据均无法解密。 |

## 配置项

| 配置项 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `server.addr` | `SERVER_ADDR` | `:8080` | 控制台、API 和 Agent 公共 CA的 HTTP 监听地址 |
| `server.trusted_proxies` | | `[]` | 认证限流采纳哪些代理发来的 `X-Forwarded-For`。填写代理 IP 或 CIDR，空列表按 TCP 对端地址计数。 |
| `agent.tls_listen` | | `:9091` | Agent 双向 TLS 连接的监听地址 |
| `agent.tls_sans` | | `["localhost", "127.0.0.1"]` | 写入 Panel TLS 证书的 IP 地址和域名，须包含 Agent 连接 Panel 时使用的全部地址 |
| `agent.listen` | `AGENT_LISTEN` | `127.0.0.1:9090` | 本地开发用的明文 Agent 监听地址。显式配置 `:9090` 仍会监听所有网络接口，设为空字符串可关闭该监听。 |
| `agent.online_threshold_seconds` | | `30` | 超过该时长未收到心跳时，主机显示为离线 |
| `enrollment.agent_endpoint` | `ENROLLMENT_AGENT_ENDPOINT` | | Agent 连接的 `host:port`，从控制台安装 Agent 时必须设置 |
| `enrollment.public_url` | `ENROLLMENT_PUBLIC_URL` | 浏览器访问控制台时使用的地址 | 主机获取公共 CA 和开发版脚本的 Panel 地址 |
| `enrollment.artifacts_dir` | `ENROLLMENT_ARTIFACTS_DIR` | `/var/lib/opscairn/cache/agents` | 远程更新包缓存根目录，默认位于工作区数据目录下，按版本标签分目录存放 |
| `enrollment.token_ttl_hours` | `ENROLLMENT_TOKEN_TTL_HOURS` | `24` | 安装命令的有效期 |
| `auth.cookie_secure` | `AUTH_COOKIE_SECURE` | `false` | 控制台启用 HTTPS 后设为 `true` |
| `auth.session_ttl_hours` | | `72` | 登录会话的有效期 |
| `database.host` | `DATABASE_HOST` | `127.0.0.1` | |
| `database.port` | `DATABASE_PORT` | `5432` | |
| `database.name`、`database.user` | `DATABASE_NAME`、`DATABASE_USER` | | 必填 |
| `database.sslmode` | | `disable` | 可选 `disable`、`require`、`verify-ca` 或 `verify-full` |
| `workspace.data_dir` | `WORKSPACE_DATA_DIR` | 镜像中为 `/var/lib/opscairn` | 保存下载的 JDBC 驱动和 Panel 的其他文件 |
| `rdp.enabled` | `RDP_ENABLED` | `false` | 通过内置的 guacd 在浏览器中使用 RDP |
| `personal_space.enabled` | `PERSONAL_SPACE_ENABLED` | `false` | 在 Panel 数据卷上为每个用户提供个人空间 |
| `personal_space.default_capacity_bytes` | `PERSONAL_SPACE_DEFAULT_CAPACITY_BYTES` | 10 GiB | 在**设置 → 个人空间**中保存配额之前使用的默认值 |
| `ai_execution.library_dir` | `AI_LIBRARY_DIR` | `/var/lib/opscairn/ai-library` | AI 文件库密文专用持久化目录 |
| `ai_execution.shell_max_duration` | `AI_EXECUTION_SHELL_MAX_DURATION` | `24h` | AI 命令的最长运行时间 |
| `server.access_log_all` | `SERVER_ACCESS_LOG_ALL` | `false` | 记录全部 HTTP 请求，而不仅是错误和慢请求 |

`auth.disabled`（`AUTH_DISABLED`）会使所有请求无需登录直接放行，仅用于本地开发。可被其他人访问的 Panel 不得启用此项。

Passkey 和 GitHub 登录在控制台的**设置 → 登录认证配置**中设置，不在此文件中配置，详见 [HTTPS 与反向代理](reverse-proxy.md#passkey-与-github-登录)。

## 启用个人空间

个人空间默认关闭。要在已有部署中启用它，请编辑与 `compose.yaml` 同目录的 `config.yaml`，添加或更新以下顶层配置。

```yaml
personal_space:
  enabled: true
```

保存后在该目录运行 `docker compose restart controlplane`。登录控制台，打开**个人空间**即可查看自己的文件。管理员可在**设置 → 个人空间**调整默认配额。

## 使用已有的 PostgreSQL

Panel 需要 PostgreSQL 14 或更高版本，测试环境使用 17。

1. 创建一个空数据库，以及拥有该数据库的账号。Panel 启动时会自动创建和升级表结构，不需要超级用户权限。pgvector 扩展为可选项。
2. 在 `compose.yaml` 中删除 `postgres` 服务、`controlplane` 下的 `depends_on` 和 `db-data` 卷，并将 `DATABASE_HOST` 改为数据库服务器的地址。
3. 将该账号的密码写入 `.env` 的 `DATABASE_PASSWORD`。在 `config.yaml` 的 `database` 下设置 `name` 和 `user`；端口不是 5432 时，同时设置 `port`。
4. 设置 `database.sslmode`。如需校验数据库服务器的证书，将 CA 证书挂载到容器中，并通过 `PGSSLROOTCERT` 指定其路径。在 `controlplane` 服务中添加：

   ```yaml
   services:
     controlplane:
       environment:
         PGSSLROOTCERT: /etc/opscairn/db-ca.pem
       volumes:
         - ./db-ca.pem:/etc/opscairn/db-ca.pem:ro
   ```

5. 执行 `docker compose up -d` 启动 Panel，然后检查 `/api/healthz`。

此后，数据库的备份和 `vector` 扩展均在该数据库服务器上管理，不再通过 Compose 处理。
