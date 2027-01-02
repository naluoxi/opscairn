# 参与贡献

[English](../../CONTRIBUTING.md) · [项目首页](../../README.zh-CN.md)

欢迎报告问题、修复缺陷和改进文档。

## 报告问题

请提供以下信息：

- Panel 镜像的版本标签（例如 `v0.5.0`），以及主机 **Agent** 页上显示的 Agent 版本；
- 主机的操作系统和接入方式（Agent 或 SSH）；
- 操作步骤、预期结果和实际结果；
- 日志或工具调用中的相关内容，并删除其中的密码、令牌和内网地址。

安全问题请按 [SECURITY.md](../../SECURITY.md) 私下报告，不要提交公开的 issue。

## 目录结构

| 目录 | 内容 |
| --- | --- |
| `controlplane/` | Panel：HTTP API、认证与授权、AI 运行时及其工具、记忆、存储、Agent gRPC 服务 |
| `agent/` | Agent：指标、终端、文件、Docker、SMART、个人空间挂载 |
| `sandbox/` | [AI Workspace](ai-workspace.md) 可选的 Linux Sandbox Connector 与卷助手 |
| `proto/` | Panel 与 Agent 共用的 gRPC 协议 |
| `web/` | Vue 3 与 TypeScript 控制台，包括各语言的翻译 |
| `deploy/` | Panel 的 Dockerfile、Compose 文件和 guacd 补丁 |
| `scripts/ci/` | 构建、打包和 CI 脚本 |

## 搭建开发环境

需要 Go 1.27（见 [go.work](../../go.work)）、Node.js 22 和 pnpm 10.18.3，以及运行开发数据库所需的 Docker。

1. 启动 PostgreSQL：

   ```sh
   docker compose -f deploy/compose.dev.yaml up -d postgres
   ```

2. 将 `config.example.yaml` 复制为 `config.yaml`，并将 `database.sslmode` 改为 `disable`。在同一目录中创建 `.env`：

   ```sh
   printf 'DATABASE_PASSWORD=opscairn-dev-only\nCREDENTIALS_MASTER_KEY=%s\n' \
     "$(go run ./controlplane/cmd/controlplane credential-key)" > .env
   ```

3. 执行 `make run` 启动 Panel。Panel 监听 `http://127.0.0.1:8080`，首次启动时输出 `admin` 账号的初始密码。
4. 启动支持热更新的控制台：

   ```sh
   cd web && pnpm install && pnpm dev
   ```

   访问 `http://localhost:5173`，API 和 WebSocket 请求会转发到 Panel。

5. 如需接入 Agent，先创建主机，再编译 Agent：

   ```sh
   go run ./controlplane/cmd/controlplane host add --name dev-host
   go build -o dist/opscairn-agent ./agent/cmd/agent
   ```

   将 `host add` 输出的 CA 证书保存为 `controlplane-ca.pem`，然后使用 `dist/opscairn-agent` 执行其输出的命令。

从控制台的 **Agent** 页安装 Agent 需要已打包的 Agent，因此仅适用于 Docker 镜像或 `make ci-build` 的构建产物，`make run` 不支持此功能。

`make sandbox-assets` 在 `dist/sandbox/` 生成 Linux amd64 和 arm64 的独立 Connector 安装包，以及内置各包 SHA-256 的 `install-sandbox.sh`。同一 Release 的导出阶段也会构建这些文件，Panel 镜像不包含 Connector 或 Workspace 镜像。使用方法见 [AI Workspace](ai-workspace.md)。

## 检查

```sh
make fmt-check vet test
make web-build
```

将 `OPSCAIRN_TEST_DSN` 指向一个可清空的 PostgreSQL 数据库后，才会运行数据库测试。前端测试通过 `pnpm run test:<名称>` 运行，完整列表见 [web/package.json](../../web/package.json)。

完整的 CI 检查需要 x86-64 Linux 和非 root 用户。该检查会下载固定版本的工具、启动临时的 PostgreSQL，并构建发布产物：

```sh
python3 scripts/ci/tools.py --output /tmp/opscairn-tools.env
. /tmp/opscairn-tools.env
scripts/ci/with-postgres.sh make ci-verify
```

## 提交 PR

- 每个 PR 只包含一项改动，并说明用户可见的变化。
- 列出已执行的检查，以及未能测试的平台。
- 界面改动请附上修改前后的截图。
- 新增的界面文字须在 `web/src/i18n/` 中补齐九种语言，`pnpm run test:i18n` 会检查是否有遗漏。
- 行为发生变化时，同步更新中英文文档。
