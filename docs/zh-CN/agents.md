# Agent

[文档](README.md) · [English](../agents.md)

Agent 是运行在受管主机上的服务程序。它通过双向 TLS 主动连接 Panel 的 9091 端口，每 3 秒上报一次指标，并承载终端会话、文件传输、Docker 操作和已批准的 AI 命令。未安装 Agent 的主机也可以通过 SSH 管理，见[主机与远程访问](hosts.md)。

当 Agent 和 Panel 都支持 zstd 时，Agent 会尝试压缩大小达到 1 KiB 的监控指标和 SMART 快照，仅在数据量减少至少 10% 时发送压缩结果。采样间隔和网卡明细保持不变，无需额外配置。

## 支持的平台

| 系统 | 架构 | 运行方式 |
| --- | --- | --- |
| Linux | amd64、arm64、armv7 | 以 root 运行的系统服务，支持 systemd、OpenRC、SysVinit、BusyBox init 和 OpenWrt procd |
| macOS | amd64、arm64 | 当前登录用户的 LaunchAgent；在管道右侧使用 `sudo /bin/bash` 安装时为 LaunchDaemon |
| Windows | amd64、arm64 | `OpsCairnAgent` 服务，以 LocalService 身份运行 |

正式版和候选版的安装命令使用与 Panel 标签一致的 [GitHub Release](https://github.com/naluoxi/opscairn/releases)。首次安装、重新接入、重装和手动更新时，受管主机从同一个 Release 获取脚本和对应架构的安装包。脚本先验证安装包的 SHA-256，再执行安装。Panel 仍负责提供公共 CA 和注册服务。升级 Panel 后请重新生成命令，旧的安装包下载地址已移除。

## 安装

在**资产管理**中打开主机，进入 **Agent** 页，选择操作系统并生成安装命令。命令包含一次性注册令牌，有效期为 24 小时。三个平台默认勾选**允许远程升级**。若只接受本机手动维护，请在生成命令前取消勾选。

在**高级选项 · 下载代理**中可指定网络代理和 HTTPS GHProxy 前缀。两项设置仅用于本次 GitHub 脚本和安装包下载，不写入 Agent 配置。Linux 和 macOS 可以分别填写 HTTP 和 HTTPS 代理。GitHub 使用 HTTPS。地址中请勿填写账号或密码。只使用可信的 GHProxy，服务运营者可以修改脚本并读取令牌。

开发构建没有发布标签，由 Panel 提供脚本。将同次构建的 `dist/agent-assets` 中对应的安装包复制到受管主机，在执行脚本的进程中设置 `OPSCAIRN_AGENT_DIR` 为该目录的绝对路径。Linux 上可将管道右侧的 `sudo sh` 改为 `sudo OPSCAIRN_AGENT_DIR=/opt/packages sh`。Windows 上先设置 `$env:OPSCAIRN_AGENT_DIR`。

- **Linux**：下载命令需要 `curl` 和 `sh`。以 root 运行时可以省略 `sudo`。安装和手动更新会检测缺少的工具及 BusyBox 命令支持的参数，使用系统已有的 APT、DNF、YUM、Zypper、Pacman、APK 或 opkg 补装 Bash、tar、flock 等依赖。必要依赖无法补齐时，脚本会在注册或停止原服务前退出。
- **macOS**：在“终端”中执行。以普通用户执行时安装 LaunchAgent，需要已登录的桌面会话；通过 `sudo` 执行时安装 LaunchDaemon，以隐藏账号 `_opscairn_agent` 运行。
- **Windows**：在 64 位 Windows 上，以管理员身份运行 Windows PowerShell 5.1 并执行。

Linux 和 macOS 安装及手动更新会尝试安装或更新 `smartmontools` 至 7.3 或更高版本。macOS 使用已有的 Homebrew，以非 root 用户运行。DSM 使用已有的 Entware，保留系统自带的 `smartctl`。Linux Agent 优先使用支持磁盘休眠保护的系统版本，必要时依次检查 `/opt/sbin/smartctl` 和 `/opt/bin/smartctl`，无需改动 PATH 或服务配置。

SMART 工具不可用时，Agent 仍会安装，部分磁盘健康数据可能缺失。采集由主机设置中的“采集磁盘健康”控制。Agent 不依赖 `smartd`，但部分发行版（如 Debian）安装软件包时会默认启用该服务。卸载 Agent 会保留已安装的依赖包。

安装完成后，主机在数秒内显示为在线。

## 文件和日志

| 安装方式 | 程序与身份 | 日志 |
| --- | --- | --- |
| Linux | 程序位于 `/usr/local/lib/opscairn-agent/`，身份位于 `/var/lib/opscairn-agent/`（OpenWrt 上为 `/etc/opscairn-agent/`） | systemd 下使用 `journalctl -u opscairn-agent`，OpenWrt 使用 `logread`，其他情况为身份目录中的 `agent.log` |
| macOS LaunchAgent | `~/Library/Application Support/OpsCairn Agent/`，身份位于其中的 `state/` | 同一目录下的 `agent.log` |
| macOS LaunchDaemon | `/Library/Application Support/OpsCairn Agent/`，身份位于其中的 `state/` | 同一目录下的 `agent.log` |
| Windows | `%ProgramFiles%\OpsCairnAgent\`，程序位于其中的 `bin\`，身份位于 `state\` | 暂不写入日志文件 |

身份目录保存 Agent 的证书和私钥，更新或重装 Agent 时必须保留。身份目录丢失后，该主机只能作为新的 Agent 重新注册。

## 反向 TCP 监听

Panel 和 Agent 在已认证的控制连接上协商 `tcp-listen-v1`，同时需要 `tcp-forward-v1` 和 `tcp-forward-half-close-v1`。请先升级 Panel，再升级 Agent。旧版 Agent 仍可使用原有隧道。能力缺失或绑定失败时，监听请求会失败，不会切换到 Panel 或其他连接。

每个监听在受管主机上绑定一个经授权的 IPv4 或 IPv6 地址和 1 至 65535 之间的固定端口。显式指定通配地址时仅监听对应地址族。Agent 先向 Panel 核验一次性凭据，再绑定端口。每个接入的 TCP 连接都有单独的凭据和数据流。每个 Agent 最多同时建立 4 个监听，监听和数据流都计入该 Agent 共用的 16 个通道额度。自动升级会等待监听关闭。

Agent 每 5 秒请求续租。控制连接断开，或控制流、监听流中任意一条连续 15 秒未收到确认时，Agent 会关闭监听及其所有连接。取消监听、强制升级或替换 Agent 连接也会触发回收。关闭成功表示 Agent 已确认释放端口。若网络中断，建议等租约到期后重试。重新连接不会恢复之前的监听。

## 更新

Panel 使用构建清单指定的 Agent 版本，包括候选版。可以跳过中间版本。管理员在**资产管理**中编辑主机，进入 **Agent** 页查看当前版本、目标版本和升级进度。刷新页面后仍能查看进行中的任务。

### 远程升级

按标准方式安装的 Linux、macOS 和 Windows Agent 可以远程升级到操作系统与架构匹配的更高版本。Agent 通过现有的双向 TLS 连接下载并校验升级包，主机无需开放新端口。受管主机无需访问 GitHub。

Panel 按需从 GitHub 下载更新包，按内嵌清单校验大小和 SHA-256，再写入持久缓存。同一平台的并发请求共享下载。准备安装包时仍可正常使用主机。下载或校验失败时，自动任务会稍后重试。立即升级若已取消或超时，请确认后重试。

管理员可在**设置 → GitHub 下载**为 Panel 单独配置 HTTPS GHProxy 前缀以及 HTTP 或 SOCKS5 代理。选择**不配置**时沿用 Panel 的环境代理。设置不会传给主机。离线部署可提前将对应 Release 的原始安装包放到 Panel 容器的 `/var/lib/opscairn/cache/agents/<标签>/` 下，保留原文件名。Panel 会先校验缓存，再通过双向 TLS 分发。

点击**测试连接**可用尚未保存的代理设置读取当前版本 Linux 安装包的文件头，不会保存设置或写入缓存。完整性校验在下载时进行。

**Agent 安装包缓存**显示当前版本已通过校验的包数量和总大小。展开**缓存详情**可查看各平台的包大小、缓存状态和失败原因。修改下载设置后先保存，再点击**全部缓存**。Panel 会在后台补齐缺失或损坏的包，离开页面不会中断下载。点击**清理缓存**并确认后，仅清理当前版本的包，保留正在下载及未完成更新任务使用的包。离线环境请先确保能重新获取这些包。

Panel 每天清理一次缓存，删除存放超过 30 天的旧版本安装包。当前版本、未完成任务引用的版本及最近 30 天内结束的任务引用的版本都会保留。

允许远程升级意味着信任 Panel 提供的可执行程序。请保护好 Panel 和镜像来源。新版继续以原服务账号运行。

- Linux 服务以 root 身份运行。
- macOS LaunchAgent 以当前登录用户运行，LaunchDaemon 以 `_opscairn_agent` 运行。远程升级后，原启动程序会运行 `state/active-agent` 中已确认的版本。
- Windows 服务以 LocalService 身份运行。安装器为服务专属 SID 授予更新 `bin\` 中的程序和启动 OpsCairnAgent 服务的权限。

### 升级设置

- **自动升级**按资产设置，默认开启。Panel 发现新版本后先排队 15 分钟。若有任务或连接，例如终端、文件传输、隧道或数据库会话，自动升级会等待空闲。关闭开关会取消等待中的自动任务，管理员仍可立即升级。
- **立即升级**可提前执行等待中的自动任务。确认后不等空闲，**可能中断正在运行的任务和连接**。升级执行期间，经过该 Agent 的新任务和连接会被拒绝，请等升级完成后再试。
- **本机禁用优先**。取消勾选**允许远程升级**，安装命令会带上 `--disable-remote-update`（Windows 为 `-DisableRemoteUpdate`），同时禁用自动升级和立即升级。Panel 仍显示该资产的自动升级设置，但无法远程解除禁用。使用当前安装脚本手动重装或降级时也会保留禁用状态。

要恢复远程升级，请在主机上编辑手动更新或重装命令。Linux 和 macOS 在发布版命令末尾加入 `--enable-remote-update`。Windows 在 PowerShell 命令末尾加入 `-EnableRemoteUpdate`。如有禁用参数，请先移除。

### 手动更新与旧版迁移

不支持远程升级的旧版 Agent 需先手动更新一次。核对目标版本和**升级后允许远程升级**选项，点击**查看更新命令**，在主机上执行命令。macOS LaunchAgent 使用原登录账号，LaunchDaemon 使用管理员 Shell。Windows 使用管理员 PowerShell。安装器会迁移可识别的标准服务配置，保留身份和接入地址。自定义服务请按原部署方式维护。systemd 覆盖配置会保留，远程升级不可用。

如果 Linux Agent 未上报安装方式，Panel 仅提供手动升级到更高版本的命令。五种服务管理器共用 `--server` 和 `--update-agent`。脚本在主机上识别架构、当前版本和服务管理器，并核对标准模板、文件权限、运行进程及其参数、身份与证书。下载后会再次核对，若进程或配置改变则停止更新。强制重装和降级仍需匹配来源版本及架构。

对于标准安装，如果两个版本相同，可以查看重装命令；如果 Panel 指定的版本更低，可以查看从当前版本降级到目标版本的命令。这两种命令包含 `--force`（Windows 为 `-Force`），保留现有 Agent 身份。开发版本不提供这些命令。

Linux 降级到不支持远程升级参数的版本时，请使用支持服务模板迁移的安装器。历史版本的安装脚本无法迁移新模板。

### 升级失败或结果未知

- 更新包校验失败或多台主机连续升级失败时，Panel 会暂停该包的自动升级。请先检查更新包和失败记录。在自动升级排队或暂停期间，仍可点击**查看更新命令**。
- 远程升级需在试运行期间取得 Panel 的确认。试运行失败时会尝试恢复旧版本。失败或回滚后，核实原因再手动重试。正式替换后不保证自动回滚，回退 Panel 也不会自动降级 Agent。
- 若显示**升级结果未知**，请检查主机上的服务状态、实际运行版本和日志，等待重新连接。确认未成功且不会继续执行后，再选择**标记未成功**。这只结束 Panel 中的任务记录，无法撤回已下发的操作。若程序无法启动，请保留身份目录和已有的程序备份（Linux 的 `.opscairn-agent.previous`、macOS 的 `state/.opscairn-agent.previous` 或 Windows 的 `bin\previous.exe`），核实备份版本和服务参数后再在主机上恢复。
- Linux **手动更新**失败时，安装器会尝试一并恢复程序和服务配置。若中途中断且安装器提示需要恢复，请用同一份已校验的安装脚本执行 `sudo sh install.sh --recover-service-update`，只传这一个参数。此命令仅恢复中断的手动更新。

## 退役与替换

在 **Agent** 页点击**退役 Agent**，会吊销该 Agent 的证书并断开连接，但不会删除主机上的文件。将资产迁移到新机器，或在身份目录丢失后重新安装时，需要先退役原 Agent。页面随后会提供替换命令，将新 Agent 注册到同一资产下。

管理员退役 Agent 时，默认保留已保存的监控数据。如需删除误接入产生的数据，可勾选**同时清除当前 Agent 的监控数据**。退役后，在新 Agent 接入前，也可以在 **Agent** 页点击**清除监控数据**。

清除操作不可撤销。它只删除该资产最近退役的 Agent 的监控快照、历史指标、聚合记录和 SMART 数据。更早的 Agent 数据、告警事件、操作审计和资产配置会保留。

## 证书

管理员可在 **设置 → 证书管理** 查看 Panel 的 CA、Agent 和已注册的 [Sandbox Connector](ai-workspace.md) 的证书状态。未注册 Connector 时，只需等待 Agent 确认。

Panel 的 CA 有效期为十年。节点证书有效期最长一年，在线节点会在剩余 30 天内自动续签。若节点证书与签发它的 CA 同时到期，请提前切换 CA，给节点留出换证时间。

### CA 轮换

轮换前请升级旧版 Connector，并尽量让所有节点保持在线。每一步都由管理员在 **证书管理** 中发起。

1. **准备 CA 轮换**。Panel 创建新 CA，继续用原 CA 签发。等待节点保存新旧两份信任并确认。
2. **切换 CA 签发**。节点使用原私钥自动换证。Connector 会等已接收的任务结束后再用新证书重连。请等每个节点的「信任已保存」和「当前 CA 证书」均显示「已确认」。
3. **移除旧 CA 信任**。节点改为只信任新 CA。等待各节点再次确认。
4. **完成轮换**。Panel 停用旧 CA。仅持有旧证书的节点将无法重新连接。

离线节点阻挡轮换时，建议先恢复连接。若必须继续，等节点断开且最后活动已超过 45 秒、所有 Agent 均满足当前步骤的条件后，管理员可单独确认跳过离线 Connector。每一步都要重新确认，操作会记入审计。跳过保留原私钥绑定和卷，旧证书失效后需用原密钥重新注册。若确定不再使用这台节点，请改用[吊销 Sandbox](ai-workspace.md#吊销-sandbox)。

如果 Connector 离线期间证书过期或旧 CA 已停用，请在**设置 → AI Workspace** 为原节点生成重新注册命令。保留 `/var/lib/opscairn-sandbox/client.key`，在原节点使用 `--upgrade` 和新令牌重新签发证书。新密钥不能接管已注册节点的数据卷。

## 修改 Panel 地址

Agent 始终使用安装时写入的接入地址。修改 `enrollment.agent_endpoint` 后，只有新生成的安装命令使用新地址。原地址需要保持可达并保留在 `agent.tls_sans` 中，否则需要退役现有 Agent 并重新注册。

## 卸载

卸载前，请先在 Panel 中退役该 Agent，使其证书失效。

在 Linux 上，安装脚本可以移除服务和程序文件，身份目录保持不变：

```sh
tag=v0.4.0  # 改为当前 Panel 的完整发布标签
curl --disable -fsSL --proto '=https' "https://github.com/naluoxi/opscairn/releases/download/$tag/install.sh" | sudo sh -s -- --uninstall
```

macOS 和 Windows 暂无卸载程序，需要手动停止并删除服务，再删除上表中的目录：

macOS 新安装使用的 launchd 标签为 `io.github.naluoxi.opscairn.agent`。远程升级和重新接入会沿用原标签，使用新版安装脚本手动更新时会迁移旧标签并保留 Agent 身份。卸载前请核对 plist 文件名。若仍为旧版，请将下面的标签替换为 `cn.naluoxi.opscairn-agent`。只执行对应安装方式的命令。

```sh
# macOS LaunchAgent
launchctl bootout gui/$(id -u)/io.github.naluoxi.opscairn.agent
rm ~/Library/LaunchAgents/io.github.naluoxi.opscairn.agent.plist
rm -r ~/Library/Application\ Support/OpsCairn\ Agent

# macOS LaunchDaemon（隐藏账号 _opscairn_agent 不会被删除）
sudo launchctl bootout system/io.github.naluoxi.opscairn.agent
sudo rm /Library/LaunchDaemons/io.github.naluoxi.opscairn.agent.plist
sudo rm -r /Library/Application\ Support/OpsCairn\ Agent
```

```powershell
# Windows：在以管理员身份运行的 PowerShell 中执行
Stop-Service OpsCairnAgent
sc.exe delete OpsCairnAgent
Remove-Item -Recurse "$env:ProgramFiles\OpsCairnAgent"
```
