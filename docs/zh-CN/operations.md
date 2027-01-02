# 运维

[文档](README.md) · [English](../operations.md)

以下命令均在部署目录中执行。Docker Compose 以目录名作为项目名，并据此命名容器和数据卷。在其他目录中启动会创建新的数据卷，得到一个空的 Panel。

## 监控数据与停机

每个数据库只运行一个 Panel。升级前请备份并停止旧版 Panel，按下方升级步骤核对 Compose 配置。回退时请恢复对应版本的备份。

Agent 每 3 秒采样，Panel 实时显示、每分钟保存。请用 `docker compose stop controlplane` 停机，预留 45 秒写入剩余数据。强制停止可能丢失当前分钟的数据。数据库故障时最多缓存 5 分钟，重启会丢失未保存的数据。

## 操作审计

管理员可以在「操作审计」中按操作查看记录。同一次 SQL 执行的准备、派发和结果会显示为一行。AI 或 MCP 调用有明确关联标识时，审批和底层执行也会归入该行。点击「详情」可按时间查看每个阶段及其原始记录。缺少可靠标识的历史事件和未建立会话的登录尝试分别显示。

时间筛选以操作的最后一条事件为准。按资源或动作筛选后，详情仍显示完整时间线。翻页期间列表保持同一份快照，点击「刷新」可查看新事件和最新结果。

时间线会按界面语言显示 AI 和 MCP 工具名称。展开事件的「技术详情」可查看原始工具标识。

![一次 MCP 容器状态查询的四个审计事件](../assets/zh-CN/mcp-timeline.png)

从数据库迁移版本 021 升级时，Panel 会自动执行 022，为审计表生成关联键和索引。迁移期间会锁定并重写审计表，请提前备份，为大型审计表预留时间和磁盘空间。成功后再次启动会跳过该迁移。若迁移失败，事务会回滚，解决报错后重新启动 Panel 即可重试。

## SSH 登录防护

从数据库版本 022 升级时，Panel 自动执行迁移 023，创建防护策略和封禁记录表。新库已包含这两张表。迁移成功后再次启动会跳过，失败时事务回滚，排除报错后重启即可重试。已有的 SSH 监听地址和认证方式保持不变。默认仅观察，PROXY Protocol 关闭。请按[登录防护](ssh-gateway.md#登录防护)核对来源 IP 后再开启自动封禁。

## AI Workspace

从数据库版本 023 升级时自动执行迁移 024 至 030，包括未部署 Sandbox 的实例。如已接入节点，还需将 Connector 状态与数据卷备份到与 Panel 相同的时间点。升级或回退前请阅读[迁移和恢复](ai-workspace.md#迁移和恢复)。

迁移 026 会在启动时将旧会话图片和 Workspace 附件全部迁出数据库。先备份数据库、数据卷和原始 `CREDENTIALS_MASTER_KEY`，并预留足够空间存放全部附件及加密开销。Panel 逐个解密、重新加密、写盘并回读校验，全部成功后才移除旧表。迁移期间应等待 Panel 启动完成。若失败，检查原密钥、目录写权限和剩余空间，修复后重新启动。事务回滚会保留旧表，已成功的迁移不会重复执行。

文件默认存放在 `/var/lib/opscairn/ai-library`。通过 `AI_LIBRARY_DIR` 或 `ai_execution.library_dir` 自定义时，请使用此 Panel 独占的持久化绝对路径，放在个人空间和 Sandbox 挂载目录之外，并将该路径纳入同步备份。数据库保存文件名、大小、引用和由主密钥加密的文件密钥。恢复时使用同一时间点的数据库和文件，以及原始主密钥。

## 备份

Panel 的备份包括以下四部分：

| 内容 | 包含的数据 |
| --- | --- |
| PostgreSQL 数据库 | 账号、授权、资产、加密的凭据、操作审计、监控历史、记忆，以及 Agent 和 Sandbox Connector 共用的 Panel CA 及其私钥 |
| `panel-data` 数据卷 | 加密的 AI 文件库、下载的 JDBC 驱动，以及个人空间的文件和账号 |
| `compose.yaml` 和 `config.yaml` | 部署配置 |
| `.env` | `CREDENTIALS_MASTER_KEY` 和数据库密码 |

每次修改 `.env` 后请单独备份，例如保存在密码管理器中，与日常备份分开存放。同时持有数据库备份和该密钥的人可以解密所有已保存的凭据。

以下脚本会短暂停止 Panel，使数据库备份与数据卷归档对应同一时间点。PostgreSQL 保持运行。

```sh
#!/bin/sh
set -eu
umask 077
dir="backup-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir "$dir"
cp compose.yaml config.yaml "$dir/"
docker compose stop controlplane
trap 'docker compose start controlplane' EXIT
docker compose exec -T postgres pg_dump -U opscairn -d opscairn -Fc > "$dir/opscairn.dump"
docker compose run --rm --no-deps -T --entrypoint tar controlplane \
  --acls --xattrs --numeric-owner -C /var/lib/opscairn -cpf - . > "$dir/panel-data.tar"
docker compose exec -T postgres pg_restore --list < "$dir/opscairn.dump" > /dev/null
echo "Backup written to $dir"
```

数据库备份中的 Panel CA 私钥未加密，备份文件应与 `.env` 同等保管。Agent 的身份保存在各受管主机本地（位置见 [Agent](agents.md#文件和日志)），如需在恢复主机时免去重新注册，也应备份身份目录。

## 恢复

恢复须在新的部署目录中进行，并在 Panel 首次启动之前完成：

1. 将 `compose.yaml`、`config.yaml` 和原 `.env` 复制到新目录。`OPSCAIRN_IMAGE` 应与备份时的版本相同，或使用更新的版本。
2. 仅启动 PostgreSQL 并导入数据库：

   ```sh
   docker compose up -d --wait postgres
   docker compose exec -T postgres pg_restore -U opscairn -d opscairn --single-transaction < backup/opscairn.dump
   ```

3. 恢复数据卷：

   ```sh
   docker compose run --rm --no-deps -T --entrypoint tar controlplane \
     --acls --xattrs --numeric-owner -C /var/lib/opscairn -xpf - < backup/panel-data.tar
   ```

4. 执行 `docker compose up -d`，使用原有账号登录，确认各主机恢复在线。

如果 Panel 在恢复前已经启动，它会创建空的数据表，导致 `pg_restore` 失败。此时在新目录中执行 `docker compose down -v` 删除数据卷，再从第 2 步重新开始。

建议定期在另一台机器上演练恢复，以确认备份可用。

## 升级

### 查看 Panel 版本

打开头像菜单中的**关于 OpsCairn**，可查看运行版本、最新正式版和预发布版，点击发行说明或版本号可在新标签页打开 GitHub Release。

只有管理员会看到更新提示。运行正式版时，仅更高的正式版会点亮头像和菜单中的红点。运行预发布版时，更高的正式版或预发布版均可点亮红点。已被正式版取代的预发布版不会提示。打开关于窗口查看后，红点消失，可用更新仍会显示。已读记录按账号保存在当前浏览器中。

Panel 启动时及之后约每 6 小时匿名检查 GitHub Releases。请求使用 GitHub 下载设置中的网络代理或环境代理，跳过 GHProxy 下载前缀。检查失败时，窗口显示未知或标明上次结果已过期。Panel 不会自动升级。

### 升级到 v0.5.0

沿用原 Compose 项目、数据卷、配置文件和 `CREDENTIALS_MASTER_KEY`。v0.4.0 的 Compose 模板可以继续使用。AI Workspace 为可选组件，使用文件库和后台 Shell 任务均无需安装 Sandbox。

| 当前版本 | Panel 启动时执行的迁移 | 已接入的 Sandbox 节点 |
| --- | --- | --- |
| v0.4.0 | 024～030 | 此版本尚无 AI Workspace |
| v0.5.0-rc.1 | 026～030 | 协议 2，需升级 |
| v0.5.0-rc.2 | 027～030 | 协议 4，需升级 |
| v0.5.0-rc.3 | 029～030 | 协议 4，需升级 |
| v0.5.0-rc.4 | 030 | 已使用协议 5，可继续使用 |

1. 等待正在运行的任务完成，再[备份部署](#备份)并单独保存 `.env`。若已接入 Sandbox，请将[节点状态和工作区卷](ai-workspace.md#迁移和恢复)与 Panel 一起备份。
2. 从 v0.4.0 或 rc.1 升级时，迁移 026 会把会话图片和工作区附件从数据库移到[加密文件库](#ai-workspace)。请确认文件库目录持久化，并为所有附件及加密开销预留空间。首次启动时等待迁移完成。
3. 在原部署目录的 `.env` 中将 `OPSCAIRN_IMAGE` 的标签改为 `v0.5.0`，保留原镜像仓库。执行以下命令。

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

4. 确认日志中迁移已完成，`/api/healthz` 返回 `ok`。登录后打开已有会话，检查图片和附件。迁移 030 为模型增加[会话缓存键和缓存有效期](ai.md#排查提示缓存用量)，已有模型默认关闭缓存键，时长沿用供应商默认值。
5. 使用 AI Workspace 时，在 **设置 → AI Workspace** 核对 Connector 协议。低于 5 时，在[原节点单独升级](ai-workspace.md#升级-sandbox-节点)，确认节点在线后再运行工作区任务。
6. 从 v0.4.0 升级后，请为受管主机[更新 Agent](agents.md#更新)，以便在主机工作区[原地保存文本文件](hosts.md)。

迁移失败时，Panel 会回滚失败的步骤。排除日志中的问题后重启，已完成的迁移会跳过。回退时请停止新版 Panel，用原镜像和主密钥[恢复升级前的备份](#恢复)。如使用 Sandbox，同时恢复对应的节点和卷。

### 升级到 v0.4.0

沿用原 Compose 项目、数据卷、配置文件和凭据主密钥。与 v0.3.0 相比，Compose 模板只新增了一行默认注释的 [SSH 服务端口映射](ssh-gateway.md#启用服务)。不使用该端口时可保留原文件。

| 当前版本 | 启动时执行的迁移 | 升级后的 SSH 接入 |
| --- | --- | --- |
| v0.3.0 | 013～023 | SSH 服务和每个账号的 SSH 接入默认关闭。已有主机和连接会获得固定的接入编号。 |
| v0.4.0-rc.1 或 v0.4.0-rc.2 | 019～023 | 保留监听、认证方式和账号接入设置。登录防护默认仅观察，PROXY Protocol 关闭。 |

安排停机前先检查[审计日志](#操作审计)的大小。迁移 022 会锁定并重写审计表，再建立索引，请预留时间和磁盘空间。需要分批升级 Agent 时，提前检查[自动升级设置](agents.md#升级设置)。

1. [备份部署](#备份)，另行保存 `.env`。备份脚本退出时会重启 Panel。
2. 在 `.env` 中仅将 `OPSCAIRN_IMAGE` 的标签改为 `v0.4.0`，保留原镜像仓库。在原部署目录执行以下命令。

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

3. 等待迁移完成，确认 `/api/healthz` 返回 `ok`。登录后核对主机、已保存的连接和审计历史。通过 Agent 使用 SSH 命令、文件传输或转发前，先查看 [Agent 更新状态](agents.md#更新)。
4. 检查[已授权应用](mcp.md#管理授权)。迁移 020 移除 MCP 联网工具及其保存的匹配词，撤销仅有联网权限的授权，混合授权保留其余权限。内置 AI 助手仍可联网。若客户端缓存了工具列表，请重新连接。
5. 使用 SSH 服务时，先核对审计中的客户端 IP，再启用[自动封禁](ssh-gateway.md#登录防护)。自定义部署还需检查 [`agent.listen`](configuration.md#配置项)。明文监听地址现在默认为回环地址，显式配置的 `:9090` 仍监听所有网卡。9091 端口的双向 TLS 连接不受影响。

迁移失败时，Panel 会回滚失败的步骤。排除日志中的问题后重启 Panel 即可继续。要退回旧版，请停止新版 Panel，用原镜像和原主密钥[恢复升级前的备份](#恢复)。旧版 Panel 无法打开已升级的数据库。

### 从 v0.2.0 升级到 v0.3.0

这两个版本的 Compose 模板相同。请在原部署目录操作，保留数据卷、`config.yaml`、数据库密码和凭据主密钥。

1. [备份部署](#备份)。备份脚本退出时会重新启动 Panel。
2. 在 `.env` 中将 `OPSCAIRN_IMAGE` 的标签改为 `v0.3.0`，保留原镜像仓库。先拉取镜像，再停止旧 Panel。

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

3. Panel 首次启动时自动执行迁移 008～012。检查日志，确认 `/api/healthz` 返回 `ok`，登录核对资产和监控历史，再检查 [Agent 更新](agents.md#更新)状态。
4. MCP 服务默认关闭。需要接入外部 AI 客户端时，请管理员[开启服务](mcp.md#开启服务)，然后由每位用户在浏览器中授权。

迁移失败时，先根据日志排除问题，再重启 Panel。需要恢复到 v0.2.0 时，请使用旧镜像和升级前的[备份](#恢复)，不要让旧 Panel 连接已升级的数据库。

### 从 v0.1.1 升级到 v0.2.0

从 v0.1.1 升级到 v0.2.0 时，先更新 Panel，再更新 Agent。请在原 Compose 项目中操作，保留原有数据卷、`config.yaml`、数据库密码和凭据主密钥。

启用了记忆向量检索时，升级会让之前只索引了开头的有效记忆重新排队。嵌入服务将收到[完整记忆内容](ai.md#记忆)，请在升级前确认服务商可以处理这些数据。

1. 完成[备份](#备份)。上面的备份脚本退出时会重新启动 Panel。
2. 对照 [v0.2.0 的 Compose 模板](https://github.com/naluoxi/opscairn/blob/v0.2.0/deploy/compose.yaml) 合并以下改动，保留自定义端口和挂载。
   - `postgres.healthcheck` 的 `interval` 改为 `60s`，`retries` 改为 `3`。
   - 删除 `controlplane` 下的 `platform: linux/amd64`，让 Docker 选择主机架构。
   - 将 `controlplane.depends_on.postgres.condition` 改为 `service_started`，并在 `controlplane` 下设置 `stop_grace_period: 45s`。
3. 将 `.env` 中 `OPSCAIRN_IMAGE` 的标签改为 `v0.2.0`。先验证配置并拉取镜像，再停止旧 Panel 并应用变更。健康检查变更会重建 PostgreSQL 容器，数据仍在原卷中。

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   ```

4. Panel 启动时自动执行数据库迁移。检查 `docker compose logs controlplane`，确认 `/api/healthz` 返回 `ok`，再登录核对资产和监控历史。
5. 对于不支持远程升级的旧 Agent，请在主机的 **Agent** 页点击**查看更新命令**，在目标主机上执行新生成的命令，[手动更新一次](agents.md#手动更新与旧版迁移)。

升级不支持回退。如需恢复到旧版本，须使用旧镜像恢复升级前的备份。

使用私密输入的版本在迁移 004 中新增 `ai_private_inputs` 表。已有 003 数据库自动升级，新库直接包含该表。迁移失败时本次事务回滚，修复权限或磁盘问题后重启 Panel。保留原凭据主密钥。备份可能包括尚未清理的加密临时输入，恢复旧备份后不要依赖备份时间之后的撤销记录。恢复服务前可在停机状态下清空该表，使所有人重新填写。

## 故障排查

| 现象 | 排查方法 |
| --- | --- |
| `/api/healthz` 未返回 `ok` | 查看 `docker compose ps` 和两个服务的日志。常见原因是 PostgreSQL 初始化后修改了 `DATABASE_PASSWORD`。 |
| 安装文件可以下载，但主机始终离线 | 在受管主机上确认可以访问 `agent_endpoint` 的 9091 端口，且该地址已列入 `agent.tls_sans`，然后查看 [Agent 日志](agents.md#文件和日志)。 |
| 重新创建容器后 Panel 数据为空，并输出了新的管理员密码 | Compose 使用了不同的项目名并创建了新的数据卷。请在原目录中启动，并通过 `docker volume ls` 查找原数据卷。 |
| 已保存的凭据无法解密 | 当前的 `CREDENTIALS_MASTER_KEY` 与加密这些凭据时使用的密钥不同。 |
| 记忆检索只返回关键词匹配结果 | 确认 Panel 数据库已启用 `vector` 扩展，并已配置记忆向量模型。 |
| 管理员密码丢失 | 其他管理员可以在**用户与授权**中当场验证本人身份后，为该账号重置密码。没有其他管理员时，执行以下命令新建管理员，并使用命令输出的密码登录：`docker compose exec controlplane controlplane user add -config /etc/opscairn/config.yaml -name rescue -role admin` |

查看服务状态和最近的日志：

```sh
docker compose ps
docker compose logs --tail 100 controlplane
docker compose logs --tail 100 postgres
```

首次启动的日志中包含初始管理员密码。分享日志前，请删除该密码以及不应公开的地址。
