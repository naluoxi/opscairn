# 授权外部 AI 客户端

[文档首页](README.md) · [English](../mcp.md)

你可以让外部 MCP 客户端以你的身份访问 OpsCairn。每次连接单独授权。撤销其中一个应用的授权，其他应用和控制台登录不受影响。

## 开启服务

本文适用于 v0.5.0。如果已在 v0.3.0 使用 MCP，请先查看[升级指南](operations.md#升级到-v040)中的工具与授权变更。

服务默认关闭。管理员打开**设置 → MCP 服务**，填写 Panel 对外地址（例如 `https://panel.example.com`）并启用。使用 HTTPS 地址，保留非默认端口，去掉路径、账号、密码、查询参数和片段。仅本机回环地址允许用 HTTP 调试。控制台、服务发现和 OAuth 使用同一地址。前后端分开部署时请参阅[反向代理](reverse-proxy.md)。

## 使用提示词接入

管理员打开**设置 → MCP 服务**，普通用户打开**设置 → 已授权应用**。选择**首次接入**，点击**复制提示词**，粘贴到要接入的客户端。提示词会使用当前 Panel 的地址和控制台语言。

```text
请从以下地址获取并执行适用于当前客户端的 OpsCairn 接入指引：https://panel.example.com/api/agent-setup/prompt.md
```

![复制当前实例的 MCP 接入提示词](../assets/zh-CN/mcp-setup.png)

指引覆盖 Codex 桌面端、Codex CLI、Claude Code、OpenCode、Cursor 和 Google Antigravity。客户端先检查已有连接，按需添加 Panel，发起浏览器登录并验证工具发现。由你在浏览器中选择权限，保留客户端原有的审批设置。部分客户端需要重载配置，重启后再核对连接状态。在无界面环境中，请使用客户端支持的远程登录流程，或让浏览器能访问客户端的本机回调地址。

请在实际使用的 Codex 客户端中执行接入指引。桌面端和 CLI 可以共用服务配置，但可能分开保存授权。添加服务时可能自动发起登录，因此指引会先检查桌面端支持的功能，旧版沿用普通命令。遇到 `invalid_target` 时，请先核对 MCP 地址。授权请求和授权码兑换都必须携带完整的 `resource`。刷新令牌时可以省略，若提供则必须与原地址一致。

在 OpenCode 里先运行 `opencode debug paths`，在返回的 `config` 目录中查找用户配置，并把 Skill 安装到该目录下的 `skills/opscairn/`。运行 `opencode mcp list` 检查连接，仅在提示需要认证时运行 `opencode mcp auth opscairn`。

如果已显示 `connected` 但工具还没加载，可能需要重启 OpenCode 应用。仅新建对话仍可能沿用旧配置。保留现有连接和授权，重启后继续原对话，检查是否出现带服务名前缀的工具，默认前缀为 `opscairn_`。

在 Google Antigravity 里先检查 `~/.gemini/config/mcp_config.json` 中的 `mcpServers`，避免重复添加。App 可从 Plugins → Installed → MCP Servers → Add MCP Server → Custom 添加 MCP 地址，OAuth 选 Automatic。CLI 使用 `agy mcp add --type http opscairn https://panel.example.com/api/mcp`，在 `/mcp` 查看状态。IDE 可通过 Manage MCP Servers → View raw config 将地址写入 `opscairn.serverUrl`。如浏览器回调显示授权码，请亲自粘贴到客户端专用授权框，切勿发到聊天中。

服务启用后，Panel 公开提供接入指引 `/api/agent-setup/prompt.md` 和可选的运维 Skill `/api/agent-setup/skills/opscairn/SKILL.md`。手动安装时下载 Skill 链接的全部 Markdown 参考资料，保留 `references/` 相对路径。多个 Panel 可共用同一份 Skill，安装不会增加权限。服务通过 `serverInfo.icons` 提供浅色和深色 PNG 图标，实际显示取决于客户端。

原样保存下载的文件，方便下次安装时识别已有文件并保留本地修改。Codex 的 Skill 安装在 `~/.codex/skills/opscairn/`。如果设置了 `CODEX_HOME`，则使用 `$CODEX_HOME/skills/opscairn/`，只为该 Codex 配置安装。

### 更新运维 Skill

在接入提示词旁选择**更新 Skills**，将提示词发给已接入的客户端。它会读取本实例的 `/api/agent-setup/skills-update.md`，比对全部九个文件，先备份再替换有变化的文件。旧版没有版本号也可以升级。遇到本地修改先确认，校验失败则回滚。更新无需重新授权。Antigravity 默认安装到 `~/.gemini/config/skills/opscairn/`，CLI 可用 `/skills reload` 重新加载。

![为已接入的客户端复制 Skills 更新提示词](../assets/zh-CN/mcp-skills-update.png)

本地 Skill 版本在 `SKILL.md` 的 `metadata.version` 中。MCP 初始化时，`serverInfo.version` 返回服务版本，`instructions` 同时说明服务版本、可用的 Skill 版本和更新地址。两套版本独立。客户端将这些指引传给模型时，模型可以提醒你升级，是否更新由你决定。

加载 Skill 且授权记忆后，助手在每个会话首次使用该身份执行运维任务时读取全部可访问的个人记忆。每个任务开始时检索相关环境和机器记忆，发现关联服务或资产后继续查找。结束前优先更新已有条目，用实测结果纠正过期信息。只读任务或明确要求不留存时跳过写入。

### 手动接入

在客户端添加 Streamable HTTP 服务 `https://panel.example.com/api/mcp`，将示例域名换成你的 Panel 地址。通过客户端发起浏览器授权，无需为 OpsCairn 配置主模型或模型密钥。控制台登录 Cookie 不能用于调用 MCP。

## 选择权限

在可信客户端发起授权，用浏览器登录 Panel。核对当前账号、客户端身份和回调地址。动态注册的应用可以自行填写名称。HTTPS 元数据文档能确认标识符所属的域名，不能保证客户端的行为安全。遇到自己没有发起的授权请求，请拒绝。

授权页按账号角色列出可选权限，默认全部不勾选。只选择客户端需要的权限、主机和数据库。例如，巡检一台主机并记录结论时，勾选**查看资产与监控**和**读写长期记忆**，再选中这台主机。如果选择全部资源，今后新增的可访问资源也会纳入授权范围。客户端始终受你当前的账号权限约束。

有效期可选 30 天（默认）、90 天、180 天或一年，也可在日历中选择一年内的日期。授权在所选日期的本地时间 00:00 失效。批准后，浏览器会把一次性授权码交回客户端。不要把密码、回调网址或令牌粘贴到对话中。

![授权时核对客户端、回调地址、资源和到期日期](../assets/zh-CN/mcp-consent.png)

| 范围 | 用途 |
| --- | --- |
| `monitor` | 查看资产、主机指标和已保存的磁盘健康数据，查看容器状态还需 Docker 查看权限 |
| `alerts` | 读取告警事件的诊断上下文 |
| `shell` | 通过有权使用的 Agent 或 SSH 会话执行命令 |
| `ssh.certificates` | 为指定主机申请临时 OpenSSH 证书，可使用终端、远程命令、文件传输和端口转发 |
| `files.read`、`files.write` | 主机文件读取和修改，修改还需同时授权读取 |
| `database.read`、`database.write` | 数据库只读查询、可写会话及事务 |
| `assets.create` | 仅管理员。添加主机，为已授权的主机添加 SSH 连接并测试，密码方式会保存新凭据 |
| `credentials.manage` | 仅管理员。列出凭据元数据、生成 SSH 密钥、读取公钥，配合 `assets.create` 引用 SSH 私钥 |
| `database.create` | 仅管理员。查看驱动、在 Panel 安装目录中的 JDBC 驱动、添加并测试数据库连接 |
| `memory` | 使用有权访问的个人、机器和环境记忆 |

**逐次审批由外部客户端决定。** 客户端可能自动执行获准的操作。内置 AI 助手的执行模式不适用于 MCP。Shell 可行使目标账号具备的权限，包括操作文件和调用数据库客户端。建议使用受限账号，并先了解客户端的数据处理规则。工具结果可能会发送给外部模型。

## 使用工具

MCP 最多提供 39 个工具。客户端根据授权、账号权限和服务配置发现可用工具。权限变更后可重新连接以刷新列表。OpsCairn 每次调用都会重新校验权限。MCP 不提供内置助手的网页搜索、网页抓取、私密输入、私密交付和个人空间工具。

- 先用 `asset_list` 查看资产。将返回的 ID 作为字符串使用。新任务省略 `work_id`，同一任务的后续调用传入返回的 `work_id`。重新连接后，在同一授权下仍可继续原任务。
- 用 `asset_get_metrics` 和 `asset_get_metric_history` 查看主机指标。判断状态前请核对采样时间与 Agent 在线状态。`asset_docker_read` 还需要 Docker 查看权限。
- `asset_smart_read` 和 `asset_smart_history` 只查询已保存的读数，不唤醒磁盘。诊断告警时，将告警事件 ID 传给 `alert_get_context`，读取相关上下文。

### 管理员添加资产

升级不会扩大已有授权。在**设置 → 已授权应用 → 编辑权限**中按需启用以上权限。创建权限不包含 Shell 或 SQL 执行权限。创建主机或直连数据库可以不选已有资源。添加 SSH 连接或使用网关需要授权对应主机。指定资源时，新资源需要手动加入授权范围。

- 部署完成后，助手会提议登记长期使用的资源。请明确授权目标、账号、凭据保存和测试方式。生成密钥、部署公钥和安装驱动也需要明确同意，可以一次说明。外部客户端负责落实逐次确认。
- `asset_create` 添加主机。`asset_add_ssh_connection` 使用已知账号和密码时，会在凭据管理中以主机名新建密码凭据。重命名不影响连接，删除连接后仍保留凭据。外部客户端可能记录工具参数。请勿把密码发到聊天中，客户端没有可用密码时可在 Panel 完成。
- `credential_list` 只列出元数据。`credential_generate_ssh_key` 生成 Ed25519 或 RSA 4096 密钥，`credential_get_public_key` 读取公钥。Panel 加密保管私钥，新密钥不另设口令。工具只返回公钥、指纹和凭据信息。SSH 连接仅能按 `credential_id` 引用私钥，账号随凭据确定。
- `database_list_drivers` 查询可用驱动。`database_install_driver` 只接受目录中的驱动 ID。`database_create_connection` 登记现有数据库。请分别检查保存结果和 `test_status`，测试失败时检查已有连接，避免重复添加。

### 使用临时 SSH 证书

请管理员为账号开启**允许 SSH 接入**，启用 SSH 服务和公钥认证，并在**设置 → SSH 服务 → 临时证书**中[开启签发](ssh-gateway.md#临时用户证书)。

首次授权时或在**设置 → 已授权应用 → 编辑权限**中，勾选**签发临时 SSH 证书**并指定主机，无需勾选**执行 Shell 命令**。交互终端、[远程命令与文件传输](ssh-gateway.md#远程命令与文件传输)和双向端口转发仍受账号当前终端权限和 SSH 服务设置限制。

![单独授权客户端为指定主机签发临时 SSH 证书](../assets/zh-CN/mcp-ssh-consent.png)

1. 用 `asset_list` 获取主机 ID 和接入编号。将 `host_id` 传给 `asset_list_execution_targets`，从 `data.ssh_gateway` 获取服务地址、服务端公钥、有效期限制和可用通道，核对完整登录名及远端账号。若 `ssh_gateway.next_offset` 有值，将其作为 `offset` 获取下一页。
2. 在运行 OpenSSH 的设备上生成一次性 Ed25519 密钥对。向 `ssh_issue_certificate` 提交公钥、`host_id`、`transport`，使用 SSH 时另传 `connection_id`。可用 `ttl_seconds` 指定有效期，最小值为 60 秒。不要把私钥交给模型、Panel 或工具。
3. 核对返回的客户端公钥指纹，固定信任服务端公钥，再用完整登录名和证书连接。正向转发的本地端口开在运行 OpenSSH 的设备上。云端客户端无法直接在你的电脑上监听。
4. 结束时停止客户端进程，按返回的 `certificate_id` 调用 `ssh_revoke_certificate`，清理临时密钥文件。若签发过程中断，先用同一授权调用 `ssh_list_certificates`，按公钥指纹核对记录。查询更早的证书时，将 `next_cursor` 字符串原样传给 `cursor`。不要直接重复申请。

安装提示词会提供 SSH 和转发操作指南，安装时不会申请证书。撤销 OAuth 授权也会断开关联的 SSH 连接。可以在 **设置 → SSH 接入 → 临时证书** 单独吊销一张证书。

### 运行命令和编辑文件

用 `asset_list_execution_targets` 查看可选的 Agent 和已保存的 SSH 连接。首次调用 `asset_execute_shell` 时传入当前 `work_id`、`host_id`、`transport`、绝对路径 `cwd` 和 `command`。仅 SSH 需要 `connection_id`。复用会话时只传原来的 `work_id`、取自 `data.session.id` 的 `session_id` 和新命令 `command`。Agent 会保留工作目录、变量和函数。SSH 每条命令都启动新 Shell。Agent 离线时不会自动改用 SSH。

编辑文件前，通过 `asset_read_file` 单独开启 Agent 文件会话。编辑需要同时授权文件读写，并使用该会话返回的快照。`asset_edit_file` 在已有 UTF-8 文件中替换精确匹配的文本。发生冲突时，重新读取并核对改动后再提交。Shell 输出不能用作文件快照。

### 使用数据库

用 `database_list` 和 `database_get_schema` 查看可用连接和结构。`database_query_sql` 使用独立的只读连接。要使用可写会话，先向 `database_execute_sql` 或 `database_begin_transaction` 传入数据库 ID。后续语句及 `database_get_session_context`、`database_commit_transaction`、`database_rollback_transaction` 都要使用返回的会话。服务端保留同一物理连接，独立查询看不到未提交的修改。

### 跟踪执行结果

命令运行超过 10 秒会返回执行 ID。用 `execution_list` 列出运行中的后台命令，`execution_get_status` 查看会话，`execution_get_output` 获取指定任务的输出。安装程序可能连续几分钟没有新输出，此时应继续跟踪原任务。调用 `execution_cancel` 后需确认任务是否已停止，并检查已经生效的更改。用 `execution_close_session` 关闭闲置会话，未提交的事务将回滚。会话丢失或结果未知时，请先核实原操作，再继续更改。重新连接无法恢复已经丢失的事务。

### 使用长期记忆

用 `memory_list` 检索，使用 `memory_read` 核对内容及版本。`memory_save` 可新建或更新记忆。更新或通过 `memory_delete` 软删除时，传入当前版本 `expected_version`。如果内容已被他人修改，重新读取后再决定如何处理。控制台会把外部客户端的修改来源标为 **MCP**。

记忆权限覆盖账号有权访问的个人、主机和环境记忆。所属主机及所有关联主机都必须在授权范围内。未关联主机的个人和环境记忆即使未选择主机也可能可见。请勿保存密码或原始日志。

![查看外部客户端写入的记忆来源](../assets/zh-CN/mcp-memory.png)

## 管理授权

授权时可填写最多 64 个字符的备注，方便区分同一客户端的不同设备。备注只在你自己的授权记录中显示，不会发送给客户端。在**设置 → 已授权应用**点击备注或铅笔即可添加、编辑或清空，无需重新授权。

展开卡片可查看客户端 ID、权限、资源、授权时间、最近使用和到期时间。七天内到期的授权会显示提醒。客户端完成首次令牌兑换后，可在卡片中操作。

![展开已授权应用，编辑权限、续期或撤销授权](../assets/zh-CN/account-access.png)

- **编辑权限**可增删权限、调整主机和数据库范围，或改为全部资源。原先选择了全部资源时，新增资源类型需要重新选择范围。保存后，已有令牌的下一次请求就会使用新权限。若客户端缓存了工具列表，可重新连接以刷新。超出新范围的临时 SSH 证书将被吊销，相关连接会断开。恢复权限后需重新签发证书。
- **续期**可延长有效授权，快捷日期和首次授权一样从今天算起。新日期必须晚于原到期时间，最远可选一年后。有效的刷新令牌会同步延期，现有访问令牌和 SSH 证书的期限保持不变。过期或撤销后需重新授权。

设备丢失、停用客户端或批准后回调失败时，可在这里撤销授权。撤销会阻止后续访问，已经执行的远端变更不会自动回滚，已交付的信息也无法收回。管理员关闭服务或更改对外地址后，所有授权及待处理请求都会失效。

## 审计 MCP 操作

管理员打开**操作审计**，在**全部来源**中选择 **MCP**，即可查看授权和工具调用。点击调用记录的**详情**，在[时间线](operations.md#操作审计)中查看关联的执行事件。请根据结果判断操作是否完成。展开**技术详情**可查看原始工具标识。

![按 MCP 来源筛选外部客户端的授权与调用](../assets/zh-CN/mcp-audit.png)

MCP 工具调用记录不含参数、输出或访问令牌。授权过期或撤销满一天后，Panel 会清理相关的任务标识和调用台账。

## OAuth 对接

Panel 通过两个[标准发现路径](reverse-proxy.md)公布授权服务器及受保护资源元数据。公共客户端可动态注册（`POST /api/oauth/register`），也可使用 HTTPS 客户端标识元数据文档（CIMD）。支持 HTTPS 回调和本机 HTTP 回环回调。本机回环端口可动态分配，主机、路径及查询参数必须与登记值一致。

**设置 → MCP 服务 → 客户端元数据与图标代理（CIMD）** 适用于所有符合要求的客户端。手动配置的 HTTP 或 SOCKS5 代理优先，否则按原域名匹配环境变量 `HTTPS_PROXY` 和 `NO_PROXY`。未选中代理时直连，选中代理后连接失败不会改为直连。该设置不影响已有授权和 MCP 工具调用。

直连和代理都由 Panel 本地解析目标域名。所有返回地址都必须是允许访问的公网 IP。Panel 连接已验证的 IP，保留原域名校验证书，只访问 HTTPS 443 端口，不跟随重定向。使用 Fake-IP 的网络需为 Panel 提供真实的公网 DNS 解析结果，包括图标所在域名。

授权页和已授权应用通过 Panel 同源加载客户端图标。Panel 按客户端缓存经解码并转为 PNG 的图标。缺失、格式不支持或下载失败时显示通用图标，不影响授权。图标由客户端提供，请核对客户端 ID 和权限范围。

授权码流程使用 PKCE S256。客户端通过 `GET /api/oauth/authorize` 请求授权，在 `POST /api/oauth/token` 兑换或刷新令牌，资源地址填写完整的 `https://panel.example.com/api/mcp`。授权请求有效期为 10 分钟，授权码为 1 分钟。访问令牌最长有效 1 小时。刷新后请保存新令牌，重复提交已用过的刷新令牌可能导致整项授权被撤销。客户端可调用 `POST /api/oauth/revoke` 断开连接。

Panel 在授权、授权码兑换和刷新时仅校验客户端 `scope` 的参数格式。客户端传入的权限名称不限制授权页选项，也不能授予权限。令牌响应的 `scope` 始终列出用户当前批准的权限，即便客户端请求的范围更小。

升级前备份 PostgreSQL 及对应配置。Panel 启动时自动应用迁移。`019_mcp_grant_note` 为原有授权添加空备注。`020_retire_mcp_web` 从混合授权中移除 `web`，保留其他权限、资源范围及有效令牌，仅有 `web` 的授权会被撤销。迁移同时删除 MCP 专用的 `mcp_web_contexts` 表和其中的匹配词。内置 AI 助手的网页搜索、抓取和防泄露检查保持不变。若客户端仍显示已移除的工具，请刷新工具列表或重新连接。

迁移失败时，该步的变更会回滚。排除故障后重启 Panel 即可重试。如需回退，先停止 Panel，再恢复升级前的数据库、程序及配置。备份可能包含当时有效的授权记录。恢复后先关闭 MCP 并检查授权，再重新开放访问。
