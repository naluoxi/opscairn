# OpsCairn 文档

[项目首页](../../README.zh-CN.md) · [English](../README.md)

从 v0.4.0 或 v0.5.0 候选版升级时，请先阅读[升级指南](operations.md#升级)，核对文件库所需空间和 Sandbox 节点版本。

初次部署请从[安装](install.md)开始，启动 Panel 并接入第一台主机。你可以为[内置 AI 助手](ai.md)配置模型，也可以通过 MCP [接入外部 AI 客户端](mcp.md)。

| 指南 | 内容 |
| --- | --- |
| [安装](install.md) | Docker Compose 部署、接入第一台主机、从源码构建、离线安装 |
| [Agent](agents.md) | 支持的平台，安装、更新、退役、卸载，文件和日志位置 |
| [AI 助手](ai.md) | 模型与缓存、文件库、后台任务、审批与记忆 |
| [AI Workspace](ai-workspace.md) | 可选 Sandbox 节点、Docker 或 Kubernetes、网络隔离与工作区管理 |
| [外部 AI 客户端](mcp.md) | MCP 服务、OAuth 授权、权限范围与撤销 |
| [主机与远程访问](hosts.md) | 监控、告警、公开监控页、终端、文件、远程桌面、Docker、网关、个人空间 |
| [SSH 接入](ssh-gateway.md) | 交互菜单、公钥、临时证书、登录防护、远程命令、文件传输与端口转发 |
| [数据库工作区](databases.md) | 连接与驱动、访问级别、事务、AI 助手执行 SQL 的方式 |
| [配置](configuration.md) | 配置项与环境变量、密钥、使用已有的 PostgreSQL |
| [HTTPS 与反向代理](reverse-proxy.md) | 使用 NGINX 代理控制台和 Agent 连接，Passkey 与 GitHub 登录 |
| [运维](operations.md) | 审计时间线、备份、恢复、升级、故障排查 |

## 组件关系

- **Panel** 以单个容器运行，提供 Web 控制台和 API，数据保存在独立的 PostgreSQL 数据库中，并调用管理员配置的模型服务。
- **Agent** 运行在每台受管主机上，通过双向 TLS 主动连接 Panel，负责上报指标，并承载终端会话、文件传输和已批准的命令。
- 未安装 Agent 的主机可通过 **SSH** 管理。业务**数据库**作为独立连接添加，使用各自的数据库账号。

修改代码或报告问题，请参阅[贡献指南](contributing.md)。
