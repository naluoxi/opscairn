<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/opscairn-b/png/dark/opscairn-horizontal-800.png">
    <img src="assets/brand/opscairn-b/png/light/opscairn-horizontal-800.png" width="300" alt="OpsCairn">
  </picture>
</h1>

<p align="center">
  让 AI 成为你的运维搭档。
</p>

<p align="center">
  <a href="https://github.com/naluoxi/opscairn/releases"><img alt="最新版本" src="https://img.shields.io/github/v/release/naluoxi/opscairn"></a>
  <a href="LICENSE"><img alt="MIT 许可证" src="https://img.shields.io/badge/license-MIT-blue"></a>
  <a href="https://github.com/naluoxi/opscairn/pkgs/container/opscairn"><img alt="GHCR" src="https://img.shields.io/badge/GHCR-24292F?logo=github&logoColor=white"></a>
  <a href="https://hub.docker.com/r/naluoxi/opscairn"><img alt="Docker Hub" src="https://img.shields.io/badge/Docker%20Hub-2496ED?logo=docker&logoColor=white"></a>
</p>

<p align="center">
  <a href="README.md">English</a> · 简体中文
</p>

## OpsCairn 是什么？

OpsCairn 是一个集服务器管理、数据库运维与 AI 辅助排障于一体的自托管控制台。

在浏览器中即可监控服务器、访问远程终端和桌面、管理文件与容器，以及操作数据库，无需在不同工具之间来回切换。

内置 AI 助手能够调用主机与数据库工具，协助分析问题并执行运维操作。支持自主接入 AI 模型，灵活控制助手的资源访问与操作权限，整个执行过程在对话中清晰可见。

也可以把 [Codex、Claude Code、Antigravity、OpenCode 或 Cursor](docs/zh-CN/mcp.md) 连接到 OpsCairn，在常用的 AI 客户端里排查告警、查看日志和查询数据库。

## v0.4.0 新功能

- **从终端连接主机**。启用 [SSH 服务](docs/zh-CN/ssh-gateway.md)后，用 OpenSSH 登录，在菜单中搜索主机，选择 Agent 或已保存的 SSH 连接。使用完整接入编号还可以执行命令、传输文件和转发端口。
- **让 AI 帮你登记资产**。安装好数据库后，管理员可以请[内置助手](docs/zh-CN/ai.md#管理员添加资产)或 [MCP 客户端](docs/zh-CN/mcp.md#管理员添加资产)添加连接、安装驱动。内置助手会逐项请你确认。
- **按自己的习惯排列资产**。拖动主机和数据库连接调整顺序。工作区沿用你的顺序，仪表盘将在线主机排在前面。
- **按操作查看审计记录**。一次操作的相关事件合并为一行。打开[详情](docs/zh-CN/operations.md#操作审计)，可以按时间查看请求、审批与执行结果。

已有部署请先阅读[升级指南](docs/zh-CN/operations.md#升级)。本次升级会重写审计表，并移除 MCP 的联网工具。SSH 服务默认关闭。

<a id="快速开始"></a>

## 安装

> [!WARNING]
> OpsCairn 目前处于早期阶段，建议先在 Homelab 或隔离测试环境中试用。在完成严格的代码审查和部署验证前，不建议将其用于生产环境或管理关键系统。

准备一台安装了 Docker Engine、Docker Compose v2 或更高版本、curl 和 OpenSSL 的 x86-64 或 ARM64 Linux 主机。将下面的 `PANEL_IP` 改为该主机的局域网地址，然后在该主机上执行：

```sh
mkdir opscairn && cd opscairn
curl -fsSL -o compose.yaml \
  https://raw.githubusercontent.com/naluoxi/opscairn/v0.4.0/deploy/compose.yaml

PANEL_IP=192.168.1.20
(
  set -eC   # 不覆盖已有的 .env 和 config.yaml
  umask 077
  cat > .env <<EOF
OPSCAIRN_IMAGE=ghcr.io/naluoxi/opscairn:v0.4.0
OPSCAIRN_LAN_IP=$PANEL_IP
DATABASE_PASSWORD=$(openssl rand -hex 32)
CREDENTIALS_MASTER_KEY=$(openssl rand -base64 32)
EOF
  cat > config.yaml <<EOF
agent:
  listen: "127.0.0.1:9090"
  tls_sans: ["$PANEL_IP"]
enrollment:
  public_url: "http://$PANEL_IP:8080"
  agent_endpoint: "$PANEL_IP:9091"
database:
  name: opscairn
  user: opscairn
personal_space:
  enabled: true  # 可选，省略此项时个人空间默认关闭
EOF
)

docker compose up -d
curl -fsS -w '\n' --retry 30 --retry-delay 2 --retry-all-errors "http://$PANEL_IP:8080/api/healthz"
docker compose logs controlplane | grep -A1 admin
```

最后一条命令输出 `admin` 账号的初始密码。在浏览器中打开 `http://<PANEL_IP>:8080` 并登录，然后：

1. 在**资产管理**中添加主机，进入该主机的 **Agent** 页，在目标主机上执行生成的安装命令。
2. 在**设置 → AI 模型**中接入模型。
3. 在 **AI 助手**中询问该主机最近一次上报的时间，展开工具调用查看查询过程。

`CREDENTIALS_MASTER_KEY` 用于解密 Panel 保存的全部凭据，请将 `.env` 另行备份到 Panel 主机以外的位置。各步骤的说明，以及从源码构建和离线安装的方法，见[安装指南](docs/zh-CN/install.md)。

Panel 以单个容器运行，提供控制台和 API，使用 PostgreSQL 存储数据；Agent 通过双向 TLS 主动连接 Panel，也可以通过 SSH 管理没有 Agent 的主机。Agent 支持 Linux、macOS 和 Windows 共七种平台组合，详见 [Agent 指南](docs/zh-CN/agents.md)。

## 截图

![仪表盘展示资产状态、网络趋势、流量排名和监控告警](docs/assets/zh-CN/monitoring.webp)

<table>
  <tr>
    <td width="50%"><img src="docs/assets/zh-CN/ai-assistant.webp" alt="AI 助手通过 SQL 查询找出报表截止日期之后的两笔订单"></td>
    <td width="50%"><img src="docs/assets/zh-CN/ssh-tui.png" alt="OpenSSH 登录后的连接菜单，当前选中 bookshop-api"></td>
  </tr>
</table>

<table>
  <tr>
    <td width="50%"><img src="docs/assets/zh-CN/host.webp" alt="主机详情：系统信息与资源历史曲线"></td>
    <td width="50%"><img src="docs/assets/zh-CN/database.webp" alt="数据库工作区与 Copilot"></td>
  </tr>
</table>

## 文档

更多功能包括告警、权限与审计，以及九种界面语言；详见下列指南。

| 指南 | 内容 |
| --- | --- |
| [安装](docs/zh-CN/install.md) | Docker Compose 部署、接入第一台主机、从源码构建、离线安装 |
| [Agent](docs/zh-CN/agents.md) | 支持的平台，安装、更新、退役、卸载，文件和日志位置 |
| [AI 助手](docs/zh-CN/ai.md) | 接入模型、发送给模型服务的数据、执行模式、记忆 |
| [外部 AI 客户端](docs/zh-CN/mcp.md) | MCP 接入提示词、OAuth 授权、权限范围与运维 Skill |
| [主机与远程访问](docs/zh-CN/hosts.md) | 监控、告警、公开监控页、终端、文件、远程桌面、Docker、网关 |
| [SSH 接入](docs/zh-CN/ssh-gateway.md) | 交互菜单、登录防护、临时证书、文件传输与端口转发 |
| [数据库工作区](docs/zh-CN/databases.md) | 连接与驱动、访问级别、事务 |
| [配置](docs/zh-CN/configuration.md) | 配置项、密钥、[启用个人空间](docs/zh-CN/configuration.md#启用个人空间)、使用已有的 PostgreSQL |
| [HTTPS 与反向代理](docs/zh-CN/reverse-proxy.md) | 使用 NGINX 代理控制台和 Agent 连接，Passkey 与 GitHub 登录 |
| [运维](docs/zh-CN/operations.md) | 备份、恢复、升级、故障排查 |

## 参与贡献

欢迎提交 issue 和 PR。开发环境搭建和问题报告要求见[贡献指南](docs/zh-CN/contributing.md)。安全问题请按 [SECURITY.md](SECURITY.md) 私下报告。

OpsCairn 采用 [MIT 许可证](LICENSE)。镜像、控制台和 Agent 中包含的第三方组件保留各自的许可证，详见[第三方声明](docs/zh-CN/third-party.md)。

OpsCairn 使用 [Apache Guacamole](https://guacamole.apache.org/) 实现 RDP，使用 [noVNC](https://novnc.com/) 实现 VNC，使用 [pgvector](https://github.com/pgvector/pgvector) 实现记忆语义检索。多主机监控界面的设计参考了 [Komari](https://github.com/komari-monitor/komari)。
