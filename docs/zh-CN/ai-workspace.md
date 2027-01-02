# AI Workspace

[文档](README.md) · [English](../ai-workspace.md)

[内置 AI 助手](ai.md)的每个会话可使用独立工作目录。此功能可选，未部署时 Panel 和原有 AI 工具照常使用。Panel 保存配置，独立的 Linux 节点运行 Connector、OpenSandbox 与执行容器。Connector 持独立证书主动向 Panel 建立 gRPC 双向连接，不占用主机资产或 Agent 身份。

## 文件传输

可将当前会话引用的文件库附件、已授权的个人空间文件导入 `/workspace`，也可以把工作区中的普通文件交付到文件库或导出到个人空间的新路径。文件库和个人空间分别计算容量。导入会替换工作区中的同名普通文件，导出到个人空间则要求目标不存在。来自受管资产的文件导入工作区时需要确认。导入和导出沿用会话的审批模式。

单文件双向传输默认上限为 1 GiB，管理员可调低文件库单文件限制。文本工具仍限制为 2 MiB。传输期间请保持源文件不变，避免操作中断。导入时工作区应有足够的可用空间暂存新文件。文件库可在未接入 Sandbox 时独立使用。

## 在独立 Linux 主机或虚拟机上安装

1. 使用 amd64 或 arm64 Linux，需 systemd 250 及以上版本、`systemd-creds`、Python 3.9+、Bash、curl、tar、coreutils、util-linux、e2fsprogs、loop 设备和支持 nftables 的内核。至少准备 2.5 GiB 内存和 `/var/lib` 下 8 GiB 可用空间，另为每个卷、镜像层、日志和系统预留容量。使用 Docker Engine 28+、本机 Unix Socket、标准 bridge 网络，关闭 rootless 与用户命名空间重映射。普通容器共享执行节点的内核，请使用与生产主机分离的节点。
2. 管理员在 **设置 → AI Workspace** 选择 **注册 Sandbox 节点**。检查 gRPC 地址。默认优先使用已配置的 Agent 对外地址，否则使用浏览器访问 Panel 的主机名和 mTLS 监听端口（默认 9091）。反向代理或端口映射场景请填写节点实际可达的地址，例如 `agent.example.com:19091`。节点还需通过 HTTPS 访问 Panel 并信任其证书，只有回环测试可用 HTTP。节点无需新增入站端口。
3. 复制安装命令，在节点的交互终端以 root 身份运行。看到令牌提示后，单独复制并粘贴注册令牌。使用 `--prompt-token` 时输入不会回显。自动化部署请省略该参数，通过安装进程的 `OPSCAIRN_SANDBOX_TOKEN` 传入令牌。安装器检查并复用现有 Docker，保留原版本。Debian 和 Ubuntu 未安装 Docker 时可先保存脚本，在交互终端确认安装 Docker CE。非交互安装必须显式传入 `--install-docker`。
4. 等待设置页显示节点在线、版本和协议。首次调用工具前配置容量。注册令牌 15 分钟有效。若首装已写入配置但注册中断或令牌过期，选择 **重新注册已有节点**，使用新令牌在原节点执行 `sudo bash install-sandbox.sh --upgrade --prompt-token`。本地安装包保留原来的 `--dir` 参数。gRPC 地址留空会沿用原值，填入新地址可纠正映射。注册仍使用原配置中的 Panel 地址，连接失败时请核对 `/etc/opscairn-sandbox/config.json` 的 `panel` 字段。

安装脚本校验同一 Release 的 Linux 安装包 SHA-256，在本机用 [Debian Dockerfile](../../deploy/sandbox/Dockerfile) 构建含 Git、Python、venv、curl、jq、ripgrep 和文本工具的镜像。构建前先检查本机的 `debian:trixie-slim` 和 OpenSandbox 1.3.1 镜像。缺少的镜像由 Docker Engine 通过 `docker pull` 拉取，沿用守护进程的代理设置。镜像标签指向 `127.0.0.1:1`，避免缓存丢失时回退到公共仓库。如误删镜像，重新执行安装脚本并传入 `--upgrade`。

本地构建 Workspace 镜像时，可在安装或升级命令后追加 `--apt-mirror https://mirrors.ustc.edu.cn`。填写 HTTP 或 HTTPS 基础地址，可含路径，不能包含凭据、查询参数或片段。安装器会追加 `/debian` 和 `/debian-security`。首次安装默认使用 Debian 官方源，升级时沿用 `/etc/opscairn-sandbox/deployment.json` 中的选择，可再次指定参数覆盖。

HTTPS 构建通过 BuildKit 临时挂载节点的 `/etc/ssl/certs/ca-certificates.crt`。HTTP 仍校验 Debian 签名，但不加密传输。该选项只影响镜像构建内的 APT。宿主机 APT 与 Docker 拉取镜像所需的网络或代理需单独配置。如果 Docker 客户端会向容器注入 `HTTP_PROXY`，请在 `noProxy` 中加入 `localhost,127.0.0.1,::1`，确保 OpenSandbox 可直接访问本地健康检查接口。接入已有 OpenSandbox 服务时使用自备镜像，不接受此参数。

开发构建先执行 `make sandbox-assets`，将 `dist/sandbox` 复制到节点，然后使用生成的安装脚本并指定 `--dir ./dist/sandbox`。已设置令牌的 root 终端可以运行以下命令。

```bash
bash ./dist/sandbox/install-sandbox.sh --dir ./dist/sandbox \
  --panel https://panel.example --grpc panel.example:9091
```

## 权限和网络隔离

[Server、execd、egress 与 Go SDK](https://github.com/opensandbox-group/OpenSandbox/releases/tag/release-1.3.1) 固定为 1.3.1。Server 监听 `127.0.0.1:18580`，容器端点仅发布到回环地址。Server 需要 Docker Socket，请按高权限凭据保护其 API Key，并限制对管理 API、Docker Socket 和执行节点账号的访问。Connector 以独立的非 root 账号运行，不加入 Docker 组。单独的 systemd Socket 按需启动卷助手，以受限接口管理有归属记录的卷。Workspace 挂载独立数据卷，以 UID/GID 1000 执行命令，不挂载宿主个人目录、Docker Socket、集群凭据、Panel 身份或模型密钥。

### OpenSandbox 凭据

安装器通过 `systemd-creds` 使用执行节点的主机密钥加密 API Key。Connector 启动时由 systemd 通过专用凭据目录提供密钥。托管 Server 的 TOML 配置单独加密，仅在服务运行时解密到受限的 `/run/opscairn-opensandbox/server.toml`，以只读方式挂入 Server。外部服务的 `--api-key-file` 原文件仍由管理员保管。

`--upgrade` 自动迁移旧配置中的 `runtime.api_key`，保留原密钥和环境变量。托管 Server 通过健康检查后，安装器删除旧的明文 `/etc/opscairn-sandbox/server.toml`。请保护或清除旧备份中的明文副本。加密只能降低单独泄露配置文件的风险，节点 root 仍可解密。

请单独保护并备份原节点的 `/var/lib/systemd/credential.secret`，恢复时保留原系统的机器身份。该密钥也可能用于其他服务。切勿覆盖其他主机的共享密钥。新主机无法直接解密原凭据，请在迁移前通过 systemd 的凭据管理工具用目标主机密钥重新加密。

### 网络管理边界

Connector 通过 OpenSandbox 在每个 Workspace 的网络命名空间内应用 [dns+nft 策略](https://github.com/opensandbox-group/OpenSandbox/blob/release-1.3.1/docs/guides/network-security.md)。默认禁止主动连接整个 Workspace 分配地址池、节点本机地址、Panel、gRPC 和 OpenSandbox 端点解析出的地址，以及额外保护的网段、链路本地地址、组播与受限广播地址。其他目的地沿用管理员已有的网络规则，不统一封锁内网或公网。默认阻止受保护地址的所有业务端口。

- **Docker** 使用专用节点的标准网桥。OpenSandbox 1.3.1 启用出站策略时不支持自定义 Docker 网络。卷助手挂载磁盘时读取默认网桥的实际子网，用于隔离其他 Workspace。不要将无关服务接入该网桥。已有节点需补充管理地址时，可在 `runtime` 对象中添加字符串数组，例如 `"control_cidrs": ["192.0.2.10/32"]`，等待任务结束后重启 Connector。
- **Kubernetes** 需明确指定 Pod 地址池及控制面地址。如需通过 IP 访问其他 Pod，请为 Workspace 单独划分地址池。使用执行 NetworkPolicy 的 CNI，入站仅允许授权的管理组件。不要通过 Service、外部 IP、Ingress 或端口转发暴露 Workspace。Connector 无法自行识别地址转换或其他集群的地址。
- **两种后端**都要用 `--control-cidrs` 补齐能访问节点、Panel 或运行时的其他地址，包括 NAT 前后地址、虚拟 IP、域名的所有候选地址和其他网卡地址。管理员须在外围网络封堵其余旁路。Connector 在执行和续租前核对策略及执行模式。地址池缺失、端点解析失败或策略不符时拒绝执行。已有连接不会被追溯过滤，变更网络或地址前请先结束任务并回收运行实例。无法满足这些条件时请勿启用节点。
- OpenSandbox 1.3.1 保留 DNS 代理流量，阻止 TCP/UDP 853，允许容器内回环、已建立连接的响应及协议基础流量。Workspace 与自身的 execd 和出站侧车共用回环地址，访问受保护的接口需要独立凭据。禁止向工作负载授予特权模式、`NET_ADMIN` 或 `NET_RAW`。代理转发策略由管理员负责，包括防止通过代理访问管理地址。请使用自有测试端点核对放行、阻止、会话间隔离及控制面隔离。
- 安装器不修改宿主防火墙、CNI 或集群网络策略。安装或启动 Docker 时，Docker 本身可能创建网桥、转发与 NAT 规则。

### 网络访问与出站例外

管理员在 **设置 → AI Workspace → 网络访问** 统一设置本节点的出站策略。Docker 和 Kubernetes 使用相同的规则。

| 模式 | 工作区可以主动访问的目标 |
| --- | --- |
| 默认允许 | 按上述边界直连公网和内网，可用 DNS。例外可放行受保护地址的指定端口。 |
| 仅允许例外 | 只能连接列出的 IP、协议和端口。禁用 DNS，代理地址请用 IP。 |
| 离线 | 禁止外部连接和 DNS。先移除所有例外。容器内回环、必要的协议报文和管理请求的响应仍保留。 |

每条例外指定一个 IPv4 或 IPv6 单播地址、TCP 或 UDP，以及升序且不重叠的端口或范围，如 `7890,8000-8010`。最多 64 条，每条备注最多 256 字节。不能使用域名、网段、回环、链路本地地址或保留端口 53、853。防火墙、CNI 和宿主网络仍须允许该流量。

例如，控制面与代理共用 `192.0.2.5` 时，选「默认允许」，仅添加 `192.0.2.5`、TCP、`7890`。程序仍能直连互联网，但无法直连该地址的 9091 端口。需要使用代理的程序可另设 `HTTPS_PROXY=http://192.0.2.5:7890`。例外不会自动代理流量。

**风险提示**　例外会向所有工作区开放指定服务。代理可能代为访问控制面或内网，出站规则只能看到代理地址。请在代理端限制可达目标和端口，并避免开放管理接口。

保存后等待节点确认。运行中的任务可继续按旧规则执行，容器空闲后会回收，下一次执行使用新配置并挂载原卷。需要立即收紧权限时，先停止任务并确认旧容器已退出。Connector 会核对自定义侧车的策略回执，镜像不匹配时拒绝执行。

## Workspace 环境变量

在 **设置 → AI Workspace → 环境变量** 添加、修改或移除变量。与网络策略一起生效。值以明文保存在 Panel 数据库和节点状态中，对本节点所有工作区可见。不要保存密钥。Panel 中的同名变量优先，移除后恢复节点本地预设。只需在保留本地预设时执行以下步骤。

在 Connector 节点执行 `sudoedit /etc/opscairn-sandbox/config.json`，在**已有的 `runtime` 对象中**添加下面的 `env` 字段。保留原有端点和镜像配置，文件属主与属组保持 `root:opscairn-sandbox`，权限保持 `0640`。

```json
{
  "env": {
    "HTTPS_PROXY": "http://proxy.example:3128",
    "HTTP_PROXY": "http://proxy.example:3128",
    "NO_PROXY": "localhost,127.0.0.1"
  }
}
```

等待任务结束后执行 `sudo systemctl restart opscairn-sandbox`。每次新建 Docker 容器或 Kubernetes Pod 时，Connector 都会通过 OpenSandbox 传入这些字符串，包括重新挂载已有数据卷时。升级会保留预设。配置代理不会改变出站规则，也不会自动允许连接代理。

该节点所有 Workspace 中的程序都能读取和输出这些值。请勿填写凭据或含密码的代理地址。Connector 不会将自身进程环境复制到工作区。删除 `env` 可清除预设。

最多设置 64 个字符串，名称须匹配 `[A-Za-z_][A-Za-z0-9_]{0,63}`。每个值最多 4096 字节，不允许空字符，名称和值合计最多 16 KiB。运行时保留 `HOME`、`TMPDIR`、`PATH`、加载器及 Shell 启动相关变量，以及以 `EXECD_`、`OPENSANDBOX_`、`OPSCAIRN_`、`LD_`、`JUPYTER_` 开头的变量。预设无效时 Connector 拒绝启动。

## 接入现有 OpenSandbox

外部部署需要自行构建 OpsCairn Egress 出站侧车。使用匹配版本和节点架构的 Sandbox 安装包，在空目录仅放入 `Dockerfile.egress` 和 `opscairn-egress`。执行 `docker build -f Dockerfile.egress -t registry.example/opscairn-egress:v1 .`，分发到所有执行节点，将 OpenSandbox 的 `[egress].image` 指向该镜像，`mode` 设为 `"dns+nft"`。请替换示例标签。托管 Docker 安装器自动完成本地构建。

传入 `--endpoint https://sandbox.example --api-key-file /root/server.key --image registry.example/workspace:v1`。安装器会检查服务版本和认证后的 API，跳过本地 Server 部署与镜像构建。Docker 后端需在 Docker 守护进程所在主机安装 Connector，并沿用相同的 bridge、回环发布、execd 认证和出站限制。密钥文件须归 root 所有，权限请设为 0600。

使用同一 Release 的 Dockerfile 构建镜像。自定义镜像时，请检查 UID 1000 无法写入镜像层，包括 `/tmp`、`/var/tmp` 和 `/run/lock`，避免绕过数据卷配额。命令使用 `/workspace/.tmp` 存放临时文件。

### 接入已有 Kubernetes 或 K3s 集群

Kubernetes 1.36+ 的 BatchSandbox 部署还需在启动工作区前启用[原生侧车](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/)启动检查。以集群管理员身份应用安装包中的[准入策略](../../deploy/sandbox/egress-kubernetes.yaml)，再标记专用命名空间。替换示例名称，切勿标记系统或共享命名空间。

```sh
kubectl apply -f egress-kubernetes.yaml
kubectl label namespace workspaces opscairn.io/workspace-egress=enabled
```

策略将 OpenSandbox 的 `egress` 容器移到初始化阶段，等待健康检查成功后才启动主容器。验证专用命名空间内缺少侧车的 Pod 被拒绝，错误策略使业务容器保持等待。普通就绪检查无法保证这一顺序。集群不支持此准入机制时请使用托管 Docker。

先部署 OpenSandbox 1.3.1 和相应的工作负载控制器。安装器只在 Linux 节点安装 Connector 与卷助手，不安装集群、Helm Chart 或存储驱动。此模式无需在 Connector 节点安装 Docker。使用已设置一次性注册令牌的 root 终端，运行 Release 中的安装脚本。

```bash
bash ./install-sandbox.sh \
  --panel https://panel.example --grpc panel.example:9091 \
  --endpoint https://sandbox.example --api-key-file /root/server.key \
  --image registry.example/workspace:v1 \
  --kubeconfig /root/pvc.yaml --namespace workspace --storage-class isolated \
  --workspace-cidrs 10.42.0.0/24 \
  --control-cidrs 10.43.0.1/32,192.0.2.10/32
```

将示例替换为本集群的实际网段。`--workspace-cidrs` 覆盖所有可能运行 Workspace 的 Pod IPv4 和 IPv6 分配池。`--control-cidrs` 至少覆盖 Kubernetes API 的 Service IP、所有节点管理地址、控制面网关及其他可达别名。两项均为逗号分隔的规范 CIDR，合计最多 128 项，单地址用 /32 或 /128。升级旧节点前，在 `config.json` 的 `runtime` 中将 `workspace_cidrs` 和 `control_cidrs` 设为相应字符串数组。

- 预装 `kubectl`，提供自包含的 kubeconfig，仅授予专用命名空间中 PVC 的 `get`、`create`、`delete` 权限。只有卷助手使用它。OpenSandbox 需在同一命名空间按需创建 Pod。
- 为 OpenSandbox Server 单独配置上游 RBAC。使用出站策略时，Server 需要在专用命名空间创建用于出站策略签名的 Secret。不要把该权限授予卷助手或工作负载。1.3.1 即使使用 BatchSandbox 也会列出 `sandbox.fast.io` 组的 `sandboxes`，缺少该组的 `list` 权限可能导致 `/v1/sandboxes` 返回 503。
- 从同版 Dockerfile 构建受信任的镜像，并让各执行节点能拉取或预先导入该版本。预导入时将上游 `[kubernetes].image_pull_policy` 设为 `"IfNotPresent"`。安装器不会发布或更新外部镜像。
- 配置 `[execd].auth_signing_key_file`。使用安全网关，或在隔离网络中让 Connector 能直达 Pod 的执行端口和出站策略端口。直连时还要禁止其他工作负载访问这些端口。保留 `dns+nft` 出站限制，并使用集群网络策略限制入站和出站。禁止主容器使用特权模式、`NET_ADMIN` 和 `NET_RAW`，禁用宿主网络、宿主目录和服务账号令牌自动挂载。在 1.3.1 中，设置 `[egress].disable_ipv6 = true` 会启用特权初始化容器。要避免该权限，请设为 `false` 并核对实际的 IPv4 和 IPv6 拒绝规则。为出站侧车单独预留 CPU 和内存。
- 让 UID/GID 1000 仅能写入数据卷。优先在存储端设置卷根目录权限。若使用 `fsGroup`，须检查包含 execd 的共享卷没有随之变为工作区用户可写。
- 每个会话独占一个随机命名的 PVC。使用强制执行申请容量且回收策略为 `Delete` 的存储，确保回收时清除旧内容。`ReadWriteOnce` 允许同节点多 Pod 挂载，须禁止其他工作负载挂载这些 PVC。仅声明 PVC 大小不能限制普通宿主目录的写入量。K3s 默认的 local-path 目录没有硬配额。请在存储侧核实容量和用量，设置页的节点磁盘指标对应卷助手所在的本地文件系统。

## 管理工作区

管理员从 **设置 → AI Workspace → 管理工作区** 查看节点已创建的会话卷，按用户或会话编号搜索，按状态和最少闲置天数筛选。其他用户的会话只显示编号、账号和资源信息。只有会话所有者可以打开会话、查看文件名、预览和下载文件。用户也可在 AI 会话顶部打开当前工作区。

- **浏览文件** 可进入子目录，每页 100 项。文本预览支持不超过 2 MiB 的 UTF-8 普通文件，最多显示前 65,536 个字符。下载上限 1 GiB。符号链接、硬链接和特殊文件不可下载。查看工作区列表不启动容器。浏览文件会更新最近使用时间，容器已释放时会提示重新启动。
- **固定** 让数据卷免于按闲置天数删除和批量删除。固定卷仍占用额度，容器仍可释放。以节点确认的状态为准。取消固定后重新计算闲置时间。固定无法防止节点吊销或存储故障，请另行备份。
- **更多 → 释放容器** 结束闲置容器并保留卷。**删除卷** 永久移除数据，保留聊天和已导出的文件。下次调用工作区工具会创建新卷。手动删除固定卷或删除带固定工作区的会话需要再次确认。
- 勾选工作区后可批量固定、释放容器或删除卷。勾选表头可选择全部筛选结果。释放和删除会跳过有任务的工作区，删除还会跳过固定卷。确认前检查数量和预计释放空间。浏览器逐个提交，离开页面会中断剩余提交。状态变化、超时或断线后先刷新核对结果。

在 Kubernetes 上，删除卷会先等待 Pod 退出，再删除 PVC。如果工作区仍显示“清理中”，Connector 会在后台继续清理，重启后也会恢复。刷新列表查看进度，无需重复提交。底层空间何时释放取决于存储驱动。

### Docker 磁盘分配

在 **设置 → AI Workspace** 选择预分配（默认）或稀疏文件。仅影响新卷。现有卷沿用原容量和分配方式，旧版卷按预分配处理。两种模式均按完整逻辑容量计入节点分配总额。管理列表按镜像已分配的磁盘块估算实际占用，含文件系统元数据。Kubernetes 使用存储类分配 PVC，实际占用请在存储端查看。

稀疏卷按需增长，挂载时启用 ext4 的 `discard`。支持回收的 loop 设备和宿主文件系统可在卷内文件删除后释放镜像所占的块。回收可能延迟，仍被进程打开的文件也可能继续占用空间。节点剩余空间不足 512 MiB 时拒绝新建稀疏卷，并根据最近采样暂停接收稀疏卷的新 AI 任务。已运行任务仍可能写满磁盘。请预留系统空间并监控节点可用空间。

## 限额与恢复

第一次 Workspace 工具调用时创建执行容器。每个 Workspace 默认 1 个 CPU、2 GiB 内存和 5 GiB 磁盘，单任务最长 30 分钟，每个节点最多 4 个并发任务，数据卷预留总额 50 GiB。节点实际容量不足时会提前拒绝分配。Docker 为每个命名卷独立分配定长 ext4 文件系统，文件系统元数据占用部分空间。已有卷保留原始大小。

最后一个前台或后台任务结束后开始计时。默认闲置 15 分钟就删除容器。下次使用时重新挂载 `/workspace`，目录内的文件和虚拟环境仍在。删除会话会同时安排删除数据卷。可配置按闲置天数自动回收数据，默认 0 表示关闭。删除前请将重要文件导出到个人空间。

并发名额、CPU 或内存不足时，节点会优先释放最久未使用的空闲容器，保留卷和正在执行的任务。若首次启动失败，节点在确认实例已停止、从未派发任务且卷归属匹配后，回收这次新建的卷。

离线保存的设置会标为待应用，可展开查看节点上次确认的值。其他管理员已更改设置时，当前草稿会保留，请核对后重新加载。节点运行中断线时仍按最后生效的配置维护资源。Connector 重启后，按天删除卷要等到首次成功同步配置。闲置容器回收和已记录的删除任务仍会继续。Server 的短期租约限制失联容器的存活时间。恢复原节点连接后可继续完成积压的删除请求。备份前暂停工作负载，成套保留下列目录。

| 路径 | 内容 |
| --- | --- |
| `/etc/opscairn-sandbox` | 私密配置、加密的 OpenSandbox 凭据及可选的 PVC 凭据 |
| `/var/lib/opscairn-sandbox` | Connector 身份与会话租约 |
| `/var/lib/opscairn-sandbox-volumes` | 卷归属记录与 Docker 数据盘文件 |
| `/var/lib/opscairn-opensandbox` | 本机生命周期 Server 状态 |

用 `journalctl -u opscairn-sandbox` 和 `journalctl -u opscairn-opensandbox` 排查连接和启动问题。卷错误可检查 `systemctl status opscairn-sandbox-volume.socket`。遇到归属或存储不匹配，先核对记录再重试，切勿按名称前缀批量删除记录或清空卷。

## 升级 Sandbox 节点

v0.5.0 要求 Connector 使用协议 5。更新 Panel 不会更新节点。rc.4 的节点已兼容，rc.1 至 rc.3 的节点需单独升级。完成[备份](#迁移和恢复)并升级 Panel 后，在原 Sandbox 节点执行以下命令。

```sh
curl --disable -fsSL --proto '=https' \
  'https://github.com/naluoxi/opscairn/releases/download/v0.5.0/install-sandbox.sh' | \
  sudo bash -s -- --upgrade
```

安装器会校验安装包、保留节点身份、配置和工作区卷，并重启服务。使用内置 Docker 后端时，安装器会在节点上重建镜像，请确认能获取基础镜像和 APT 依赖。使用[外部 OpenSandbox](#接入现有-opensandbox) 时，需自行更新配套的 Egress 镜像和配置。回到 **设置 → AI Workspace**，确认节点在线且协议为 5。

在线节点会自动续签。管理员可在 [设置 → 证书管理](agents.md#ca-轮换) 查看 Connector 的 CA 轮换进度。

## 吊销 Sandbox

确定不再使用当前节点时，管理员可在 **设置 → AI Workspace** 选择 **吊销 Sandbox** 并确认。在线和离线节点均可吊销。Panel 断开连接，作废原证书和未使用的注册令牌，解除私钥绑定，并将操作写入审计。该节点不再参与 CA 轮换。

聊天记录和已导出的附件会保留。所有旧会话的工作目录按已清空处理，原节点的待清理请求同时移除。用新令牌接入替代节点后，旧会话首次调用工作区工具会创建空卷。吊销无法撤销，请先导出需要的文件。

吊销不会卸载旧主机上的服务或擦除磁盘。旧节点可能仍按最后生效的策略清理闲置卷。退役时请另行停止旧 Connector，核对备份和存储归属后再清理文件。

## 迁移和恢复

从 028 升级时，[迁移 029](../../controlplane/migrations/029_workspace_pin.sql) 为会话卷增加删除确认标识，已有工作区默认未固定。节点持久化实际固定状态。若固定操作的回执丢失，删除会话时仍可能要求再次确认。迁移在事务内执行，失败后排除故障并重启，已成功的版本不会重复执行。回退时成套恢复升级前的 Panel、Connector、数据库和卷备份。

从数据库版本 023 升级时，即使未部署 Sandbox，Panel 也会依次执行[迁移 024](../../controlplane/migrations/024_ai_workspace.sql) 和[迁移 025](../../controlplane/migrations/025_workspace_node.sql)。024 新增节点注册、会话卷映射、清理记录和加密的会话导出文件，并允许 Workspace 执行会话。025 记录配置版本、节点回执和证书轮换进度，保留已有身份与设置。随后[迁移 026](../../controlplane/migrations/026_ai_library.sql) 会将历史会话图片及交付附件全量转入加密文件库，并逐个校验，完成后删除旧数据表。已在 025 的实例从 026 开始执行。新数据库直接使用最新结构。升级前确认 Panel 可用原有的 `CREDENTIALS_MASTER_KEY`，且文件库目录（默认 `/var/lib/opscairn/ai-library`）可写、有足够的存储空间并已纳入备份。单次迁移失败时该事务回滚，排除故障后重启 Panel，已完成的迁移不会重复执行。

升级前请结束任务，等待闲置容器回收，停止 Panel 和 Connector，并暂停本地 Server 或外部存储写入。按[运维指南](operations.md#备份)备份 Panel，**在同一时间点**备份上表中的目录及外部卷，保留文件权限、归属、卷标签和加密密钥。Docker 数据盘文件请在卸载文件系统后备份。仅备份 Panel 无法恢复 Workspace 中的文件。

恢复时，在两端启动前成套还原数据库、Panel 文件和密钥、Connector 状态、卷归属记录和实际存储。对照卷记录检查 Kubernetes PVC 的 UID 和 Docker 卷标签。新建的同名 PVC 具有不同的身份。归属不匹配时请保持 Connector 停止，恢复原始存储记录。依次启动生命周期服务、Panel 和 Connector，检查节点状态后再开放任务。回退至 026 之前的 Panel 时，停止 Connector，使用匹配的旧版 Panel 和**迁移前的备份**还原。
