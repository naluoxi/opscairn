# 运维

[文档](README.md) · [English](../operations.md)

以下命令均在部署目录中执行。Docker Compose 以目录名作为项目名，并据此命名容器和数据卷。在其他目录中启动会创建新的数据卷，得到一个空的 Panel。

## 监控数据与停机

每个数据库只运行一个 Panel。升级前请备份并停止旧版 Panel，同步更新 Compose 模板中的数据库健康检查、启动依赖和停机宽限时间。回退时请恢复对应版本的备份。

Agent 每 3 秒采样，Panel 实时显示、每分钟保存。请用 `docker compose stop controlplane` 停机，预留 45 秒写入剩余数据。强制停止可能丢失当前分钟的数据。数据库故障时最多缓存 5 分钟，重启会丢失未保存的数据。

## 备份

完整备份包括以下四部分：

| 内容 | 包含的数据 |
| --- | --- |
| PostgreSQL 数据库 | 账号、授权、资产、加密的凭据、操作审计、监控历史、记忆，以及 Agent CA 及其私钥 |
| `panel-data` 数据卷 | 下载的 JDBC 驱动，以及个人空间的文件和账号 |
| `compose.yaml` 和 `config.yaml` | 部署配置 |
| `.env` | `CREDENTIALS_MASTER_KEY` 和数据库密码 |

`.env` 在安装后不再变化，单独备份一次即可，例如保存在密码管理器中，并与日常备份分开存放。同时持有数据库备份和该密钥的人可以解密所有已保存的凭据。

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

数据库备份中的 Agent CA 私钥未加密，备份文件应与 `.env` 同等保管。Agent 的身份保存在各受管主机本地（位置见 [Agent](agents.md#文件和日志)），如需在恢复主机时免去重新注册，也应备份身份目录。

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

1. 执行备份。
2. 修改 `.env` 中 `OPSCAIRN_IMAGE` 的版本号，然后拉取镜像并重新创建 Panel 容器：

   ```sh
   docker compose pull controlplane
   docker compose up -d controlplane
   ```

3. Panel 启动时自动执行数据库迁移。检查 `docker compose logs controlplane` 和 `/api/healthz` 后登录确认。
4. 主机的 **Agent** 页显示**查看更新命令**时，在该主机上执行此命令。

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
