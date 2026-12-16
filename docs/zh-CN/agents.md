# Agent

[文档](README.md) · [English](../agents.md)

Agent 是运行在受管主机上的服务程序。它通过双向 TLS 主动连接 Panel 的 9091 端口，每 3 秒上报一次指标，并承载终端会话、文件传输、Docker 操作和已批准的 AI 命令。未安装 Agent 的主机也可以通过 SSH 管理，见[主机与远程访问](hosts.md)。

## 支持的平台

| 系统 | 架构 | 运行方式 |
| --- | --- | --- |
| Linux | amd64、arm64、armv7 | 以 root 运行的系统服务，支持 systemd、OpenRC、SysVinit、BusyBox init 和 OpenWrt procd |
| macOS | amd64、arm64 | 当前登录用户的 LaunchAgent；通过 `sudo` 安装时为 LaunchDaemon |
| Windows | amd64、arm64 | `OpsCairnAgent` 服务，以 LocalService 身份运行 |

Panel 镜像包含上述七个版本的安装包，与 Panel 构建自同一次提交。

## 安装

在**资产管理**中打开主机，进入 **Agent** 页，选择操作系统并生成安装命令。命令包含一次性注册令牌，有效期为 24 小时。

- **Linux**：以 root 身份或通过 `sudo` 执行。主机需要安装 bash、curl、tar、sha256sum 和 flock。
- **macOS**：在“终端”中执行。以普通用户执行时安装 LaunchAgent，需要已登录的桌面会话；通过 `sudo` 执行时安装 LaunchDaemon，以隐藏账号 `_opscairn_agent` 运行。
- **Windows**：在 64 位 Windows 上，以管理员身份运行 Windows PowerShell 5.1 并执行。

安装完成后，主机在数秒内显示为在线。

## 文件和日志

| 安装方式 | 程序与身份 | 日志 |
| --- | --- | --- |
| Linux | 程序位于 `/usr/local/lib/opscairn-agent/`，身份位于 `/var/lib/opscairn-agent/`（OpenWrt 上为 `/etc/opscairn-agent/`） | systemd 下使用 `journalctl -u opscairn-agent`，OpenWrt 使用 `logread`，其他情况为身份目录中的 `agent.log` |
| macOS LaunchAgent | `~/Library/Application Support/OpsCairn Agent/`，身份位于其中的 `state/` | 同一目录下的 `agent.log` |
| macOS LaunchDaemon | `/Library/Application Support/OpsCairn Agent/`，身份位于其中的 `state/` | 同一目录下的 `agent.log` |
| Windows | `%ProgramFiles%\OpsCairnAgent\`，身份位于其中的 `state\` | 暂不写入日志文件 |

身份目录保存 Agent 的证书和私钥，更新或重装 Agent 时必须保留。身份目录丢失后，该主机只能作为新的 Agent 重新注册。

## 更新

当 Panel 内置的 Agent 版本更高时，在主机的 **Agent** 页点击**查看更新命令**，然后在主机上执行。正式版和候选版都支持直接升级，可以逐次升级（`v0.1.0 → v0.1.1-rc.1 → v0.1.1-rc.2 → v0.1.1`），也可以跳过中间版本。

如果 Linux Agent 未上报安装方式，Panel 仅提供手动升级到更高版本的命令。脚本会在替换前核对正在运行的标准 systemd 服务、程序路径、版本和 Agent 身份。其他安装方式请沿用原部署流程。

对于标准安装，如果两个版本相同，可以查看重装命令；如果 Panel 内置版本更低，可以查看从当前版本降级到目标版本的命令。这两种命令包含 `--force`（Windows 为 `-Force`），保留现有 Agent 身份。开发版本不提供这些命令。在 Linux 上，如果替换后的服务启动失败，更新脚本会恢复原程序。

## 退役与替换

在 **Agent** 页点击**退役 Agent**，会吊销该 Agent 的证书并断开连接，但不会删除主机上的文件。将资产迁移到新机器，或在身份目录丢失后重新安装时，需要先退役原 Agent。页面随后会提供替换命令，将新 Agent 注册到同一资产下。

## 证书

Agent 证书有效期为一年，剩余 30 天时自动续期。Panel 的 CA 有效期为十年，可在**设置 → Agent 证书**中轮换。

## 修改 Panel 地址

Agent 始终使用安装时写入的接入地址。修改 `enrollment.agent_endpoint` 后，只有新生成的安装命令使用新地址。原地址需要保持可达并保留在 `agent.tls_sans` 中，否则需要退役现有 Agent 并重新注册。

## 卸载

卸载前，请先在 Panel 中退役该 Agent，使其证书失效。

在 Linux 上，安装脚本可以移除服务和程序文件，身份目录保持不变：

```sh
curl -fsSL -o install.sh http://<PANEL_IP>:8080/api/agent/install.sh
sudo bash install.sh --uninstall true
```

macOS 和 Windows 暂无卸载程序，需要手动停止并删除服务，再删除上表中的目录：

```sh
# macOS LaunchAgent
launchctl bootout gui/$(id -u)/cn.naluoxi.opscairn-agent
rm ~/Library/LaunchAgents/cn.naluoxi.opscairn-agent.plist
rm -r ~/Library/Application\ Support/OpsCairn\ Agent

# macOS LaunchDaemon（隐藏账号 _opscairn_agent 不会被删除）
sudo launchctl bootout system/cn.naluoxi.opscairn-agent
sudo rm /Library/LaunchDaemons/cn.naluoxi.opscairn-agent.plist
sudo rm -r /Library/Application\ Support/OpsCairn\ Agent
```

```powershell
# Windows：在以管理员身份运行的 PowerShell 中执行
Stop-Service OpsCairnAgent
sc.exe delete OpsCairnAgent
Remove-Item -Recurse "$env:ProgramFiles\OpsCairnAgent"
```
