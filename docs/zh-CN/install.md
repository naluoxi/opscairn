# 安装

[文档](README.md) · [English](../install.md)

本文介绍如何使用 Docker Compose 在一台主机上运行 Panel 及其 PostgreSQL 数据库，并通过 Agent 接入第一台受管主机。

## 环境要求

| 位置 | 要求 |
| --- | --- |
| Panel 主机 | x86-64 或 ARM64 Linux，安装 Docker Engine、Docker Compose v2 或更高版本、curl 和 OpenSSL，具有固定的局域网地址 |
| 受管主机 | Linux、macOS 或 Windows，各平台的要求见 [Agent](agents.md) |
| 网络 | 浏览器和受管主机可以访问 Panel 的 TCP 8080 端口，受管主机还需要能访问 TCP 9091 端口 |

8080 端口以明文 HTTP 提供控制台、API 和 Agent 公共 CA，仅适用于可信的局域网。9091 端口承载 Agent 的双向 TLS 连接。如需通过域名或公网访问控制台，请先按 [HTTPS 与反向代理](reverse-proxy.md) 配置 HTTPS。

SSH 服务默认关闭，Compose 也未映射 `2222` 端口。如需通过 OpenSSH 连接，请按 [SSH 接入指南](ssh-gateway.md#启用服务)配置。

## 1. 安装并启动 Panel

将 `PANEL_IP` 改为 Panel 主机的局域网地址，在准备存放部署目录的位置执行整个命令块。命令会新建 `opscairn` 目录。如果目录已存在，或下载、密钥生成、配置写入或校验失败，安装会在启动容器前停止。

```sh
(
  set -eC
  umask 077
  PANEL_IP=192.168.1.20
  mkdir opscairn
  cd ./opscairn
  curl -fsSL https://raw.githubusercontent.com/naluoxi/opscairn/v0.5.0/deploy/compose.yaml > compose.yaml

  db_password=$(openssl rand -hex 32)
  master_key=$(openssl rand -base64 32)
  cat > .env <<EOF
OPSCAIRN_IMAGE=ghcr.io/naluoxi/opscairn:v0.5.0
OPSCAIRN_LAN_IP=$PANEL_IP
DATABASE_PASSWORD=$db_password
CREDENTIALS_MASTER_KEY=$master_key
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

  docker compose config --quiet
  docker compose up -d
  curl -fsS -w '\n' --retry 30 --retry-delay 2 --retry-all-errors "http://$PANEL_IP:8080/api/healthz"
  docker compose logs controlplane | grep -A1 admin
)
```

返回 `ok` 表示 Panel 已启动并能连接数据库。最后一条命令显示首次启动时生成的 `admin` 初始密码。在浏览器中打开 `http://<PANEL_IP>:8080`，以 `admin` 登录，然后在右上角的账号菜单中修改密码。

命令结束后仍在原目录。后续执行 Compose 命令前，请先进入新建的 `opscairn` 目录。

## 2. 检查部署文件

`compose.yaml` 定义了 PostgreSQL 17（含 pgvector）和 Panel 两个服务。

`.env` 由 Docker Compose 读取：

- `OPSCAIRN_IMAGE`：Panel 镜像。也可使用 Docker Hub 上的 `naluoxi/opscairn:v0.5.0`。已有部署请参阅[升级指南](operations.md#升级)。
- `OPSCAIRN_LAN_IP`：8080 和 9091 端口的发布地址。
- `DATABASE_PASSWORD`：Panel 数据库账号的密码。
- `CREDENTIALS_MASTER_KEY`：加密 Panel 保存的全部机密，包括 SSH 和数据库密码、模型 API Key、TOTP 密钥等。**请将其备份到 Panel 主机以外的位置。** 缺少原密钥时，恢复后的 Panel 无法解密这些数据。

`config.yaml` 由 Panel 读取：

- `agent.tls_sans`：写入 Panel TLS 证书的地址。Agent 会校验该证书，因此 Agent 连接 Panel 时使用的每个 IP 地址或域名都必须列出。
- `enrollment.public_url`：受管主机获取公共 CA 的 Panel 地址。`enrollment.agent_endpoint`：Agent 的连接地址。
- `agent.listen`：开发用的明文 Agent 监听地址，此处限定为容器内的回环地址。
- `personal_space.enabled` 为每个用户启用 Panel 上的文件空间。已有部署请参阅[启用个人空间](configuration.md#启用个人空间)。

`set -C` 使命令在文件已存在时终止，不会覆盖已有文件，因此重复执行不会替换已生成的密钥。其他配置项见[配置](configuration.md)。

## 3. 接入第一台主机

1. 打开**资产管理**，添加主机，进入该主机的 **Agent** 页。
2. 选择操作系统并生成安装命令，在目标主机上执行（Linux 需要 root 权限或 `sudo`）。脚本校验安装包的 SHA-256，然后通过 9091 端口完成注册。主机从 [GitHub Releases](agents.md#安装) 下载脚本和安装包。
3. 数秒后主机显示为在线，**仪表盘**中开始显示其指标。

如果安装文件可以下载但主机始终离线，请确认目标主机能够访问 `agent_endpoint`，且该地址已列入 `tls_sans`。在 Linux 上可通过 `sudo journalctl -u opscairn-agent -n 50` 查看 Agent 日志。

## 后续步骤

- 在**设置 → AI 模型**中接入模型，然后使用 [AI 助手](ai.md)。
- 在局域网以外开放控制台之前，先配置 [HTTPS](reverse-proxy.md)。
- 启用记忆的语义检索。随附的 PostgreSQL 镜像已包含 pgvector，在 Panel 数据库中启用该扩展后，在**设置 → 记忆向量模型**中配置嵌入模型：

  ```sh
  docker compose exec postgres psql -U opscairn -d opscairn -c 'CREATE EXTENSION IF NOT EXISTS vector;'
  ```

- 配置[备份](operations.md#备份)。

## 从源码构建镜像

在 Panel 主机（x86-64 或 ARM64 Linux）上进入仓库根目录构建镜像。部署时使用同一份源码中的 `deploy/compose.yaml`，由 Docker 自动选择主机架构。

```sh
docker buildx build --load \
  --build-arg SOURCE_REVISION="$(git rev-parse HEAD)" \
  -f deploy/Dockerfile -t opscairn:local .
```

在仓库根目录执行第 1 步的命令块，将下载命令替换为 `cp ../deploy/compose.yaml ./compose.yaml`，并将块内的镜像设置改为 `OPSCAIRN_IMAGE=opscairn:local`。`SOURCE_REVISION` 必须是完整的提交哈希。未指定 `--build-arg RELEASE_VERSION=vX.Y.Z` 时，构建结果为开发版本（`v0.0.1-dev-` 加提交号），通过开发版本安装的 Agent 不会收到原地更新。

## 离线安装

在可以联网的机器上按目标主机的架构拉取并导出两个镜像。目标主机为 ARM64 时，将下面两处 `linux/amd64` 改为 `linux/arm64`。这一步只准备 Panel 和数据库，安装 Agent 仍需访问[发布文件](agents.md#安装)。

```sh
docker pull --platform linux/amd64 ghcr.io/naluoxi/opscairn:v0.5.0
docker pull --platform linux/amd64 pgvector/pgvector:0.8.7-pg17-bookworm
docker save -o opscairn-images.tar ghcr.io/naluoxi/opscairn:v0.5.0 pgvector/pgvector:0.8.7-pg17-bookworm
```

将 `opscairn-images.tar` 和 `compose.yaml` 放在 Panel 主机的同一目录中，执行 `docker image load -i opscairn-images.tar`。在该目录执行第 1 步的命令块，将下载 `compose.yaml` 的那一行替换为 `cp ../compose.yaml ./compose.yaml`，并将启动命令改为 `docker compose up -d --pull never`。
