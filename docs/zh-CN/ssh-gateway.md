# SSH 接入

[主机与远程访问](hosts.md) · [English](../ssh-gateway.md)

## 启用服务

Panel 内置的 SSH 服务默认关闭。先设置 `CREDENTIALS_MASTER_KEY`，再由管理员打开**设置 → SSH 服务**。Panel 用主密钥加密保存 Ed25519 服务端密钥，请妥善备份主密钥和 PostgreSQL。

![SSH 服务设置](../assets/zh-CN/ssh-server.png)

Panel 默认监听 `127.0.0.1:2222`。使用 Docker 时，容器内监听 `0.0.0.0`，只向可信网络发布端口。对外地址和端口填写客户端实际访问的入口。

使用负载均衡时单独配置 TCP 监听。现有 `/api/` HTTP 反代只承载管理请求。服务显示“监听中”后再连接。端口占用时可释放端口或改用其他端口，Panel 会自动重试。

## 允许账号接入

管理员在**用户与授权 → 编辑用户**中开启**允许 SSH 接入**。所有账号（含管理员）默认关闭。关闭后会拒绝新登录并断开该账号已有的 SSH 连接和转发。网页终端、资产权限和其他 MCP 工具不受影响。

![允许 SSH 接入](../assets/zh-CN/ssh-account.png)

## 登录

在**设置 → SSH 接入 → 公钥**中添加 OpenSSH `.pub` 文件中的一行公钥，私钥留在本机。支持 Ed25519、ECDSA 和 2048 至 8192 位 RSA。系统丢弃注释，拒绝证书、多把公钥和 `authorized_keys` 选项。添加和吊销时需要验证身份。可用 `ssh-keygen -lf ~/.ssh/id_ed25519.pub` 核对公钥指纹。

![SSH 登录公钥](../assets/zh-CN/ssh-login-keys.png)

公钥只验证账号。可用通道沿用账号已有的 Agent 终端权限和具体 SSH 连接的终端权限。只有主机查看权限时无法使用终端。公钥登录无需动态验证码。管理员也可开启交互式密码认证，使用账号密码登录，已绑定 TOTP 的账号还要输入动态验证码。使用 `keyboard-interactive`，未启用 TOTP 时可用 `sshpass`。未启用 TOTP 的账号在交互终端连接资产前会看到英文公网风险警告。

## 打开终端

在**连接命令**中选择通道，首次连接时核对 OpenSSH 显示的服务端指纹。第一个 `+` 之前是 OpsCairn 登录名。Agent 终端使用 Agent 的运行身份。已保存的 SSH 连接使用配置的远端账号，并校验目标主机密钥。

![选择通道和复制命令](../assets/zh-CN/ssh-connect.png)

```sh
ssh -p 2222 admin+001+02@ops.example.com
ssh -p 2222 admin+001@ops.example.com
ssh -p 2222 admin@ops.example.com
```

第一条直连[主机 001 的连接 02](hosts.md#ssh-接入编号)，编号可省略前导零。第二条在该主机只有一条授权通道时自动选中，多条时显示菜单，离线通道也计入。第三条直接进入菜单。输入 `/名称` 搜索，输入 `001+02` 选择，输入 `q` 退出。同一条 SSH 连接固定使用所选通道。保存配置时请写完整登录名并设置 `ControlPath none`。

终端要求交互式 PTY。远程 exec、SFTP、SCP、X11、SSH Agent 转发和 Unix 套接字转发均未开放。SSH 接入不会挂载个人空间。

## 本地端口转发

在**连接命令**中选中连接和转发方式。每个请求沿用所选连接的终端权限。转发前请升级 Agent，旧版缺少 TCP 半关闭能力时仍可打开终端。已保存的 SSH 连接还须符合远端 sshd 的 `AllowTcpForwarding` 和 `PermitOpen` 设置。

![本地端口转发](../assets/zh-CN/ssh-forward.png)

以下示例分别访问主机 001 自己的 PostgreSQL、它能访问的内网 Web 服务，以及通过该主机使用 SOCKS、标准输入输出和 SSH 跳板。

```sh
ssh -o ControlPath=none -N -o ExitOnForwardFailure=yes -p 2222 -L 127.0.0.1:15432:127.0.0.1:5432 admin+001+01@ops.example.com
ssh -o ControlPath=none -N -o ExitOnForwardFailure=yes -p 2222 -L 127.0.0.1:18080:192.168.1.20:8080 admin+001+02@ops.example.com
ssh -o ControlPath=none -N -o ExitOnForwardFailure=yes -p 2222 -D 127.0.0.1:1080 admin+001+01@ops.example.com
ssh -o ControlPath=none -p 2222 -W 192.168.1.20:22 admin+001+01@ops.example.com
ssh -o ControlPath=none -J admin+001+02@ops.example.com:2222 ops@192.168.1.20
```

`-L` 和 `-D` 的监听位于运行 OpenSSH 的设备。请在该设备上测试实际服务，`ExitOnForwardFailure` 只能确认监听成功。目标由选定主机连接，支持 IPv4、IPv6 单播和回环地址，`localhost` 固定为 `127.0.0.1`。不解析其他域名，拒绝链路本地、未指定及组播地址。使用 `-J` 时须单独校验最终主机密钥并登录。审计记录每条流的目标、时长和字节数，不保存传输内容。

## 反向端口转发

用 `-R` 在选定主机监听，把请求转回运行 OpenSSH 的设备。例如让主机 001 从自己的 8080 端口访问客户端的 3000 端口。

![反向端口转发](../assets/zh-CN/ssh-reverse.png)

```sh
ssh -o ControlPath=none -N -o ExitOnForwardFailure=yes -p 2222 -R 127.0.0.1:8080:127.0.0.1:3000 admin+001+01@ops.example.com
```

请指定固定端口。默认只允许回环地址，`localhost` 固定为 `127.0.0.1`。如需其他设备访问，管理员须先在 **SSH 服务**中开启“允许反向转发对外监听”。建议绑定指定网卡的 IP，`0.0.0.0` 可能在全部 IPv4 网卡开放服务。最终目标由客户端决定，Panel 只能审计远端监听和连接来源。

- Agent 需要升级到支持反向监听的版本。控制链路中断后，Agent 会在租约到期时自行关闭监听及关联连接。
- 使用已保存的 SSH 连接时，先在 **SSH 服务 → SSH 反向监听**确认目标账号实际生效的 `GatewayPorts`。选 `no` 时只允许 `127.0.0.1` 和 `::1`，`clientspecified` 支持明确指定监听地址。`yes` 可能把回环监听改成全网监听，不能使用。还要检查 `AllowTcpForwarding` 和 `PermitListen`。SSH 协议的响应无法证明实际绑定地址，变更 sshd 前应先撤销确认。连接的信任版本变化后，原确认自动失效。
- 在**在线连接**中查看监听。每条 SSH 连接最多支持八个监听，可使用 OpenSSH 控制套接字取消其中一条转发，也可以断开连接回收全部监听和数据流。

迁移 016 新增对外监听开关、sshd 配置确认和临时监听记录。对外监听默认关闭。回退 Panel 和数据库前，请停止监听并核对远端端口。

## 临时用户证书

管理员可在 **设置 → SSH 服务 → 临时证书** 开启签发。独立的 Ed25519 用户证书 CA 密钥由凭据主密钥加密保存。签发还要求 SSH 服务和公钥认证已开启，客户端的 OAuth 授权有效、包含目标主机并明确允许申请临时证书。管理接口不提供签发入口。

![临时证书设置](../assets/zh-CN/ssh-ca.png)

客户端只提交新生成的 Ed25519 公钥。证书必须配合对应私钥和完整登录名使用，绑定所选的 Agent 或 SSH 连接，支持终端和双向转发，仍受账号当前终端权限和服务设置限制。公钥登录无需 TOTP。个人登录公钥与临时公钥应分开使用。

证书默认有效期为 30 分钟。默认值和上限可设为 1 至 1440 分钟，调整仅影响新证书。证书最晚在 OAuth 授权到期时失效。前往 **SSH 接入 → 临时证书** 查看或吊销自己的证书。证书到期或吊销后，关联连接和监听会关闭。关闭签发或轮换 CA 会吊销所有有效临时证书，个人公钥和服务端密钥不受影响。

![查看和吊销临时证书](../assets/zh-CN/ssh-certificates.png)

迁移 017 新增 CA、临时证书记录及连接关联。回退前请关闭签发，确认相关连接已断开，再恢复配套的 Panel 和数据库备份。恢复后先轮换 CA 再重新开启签发，防止备份恢复已吊销证书。

## 断开与恢复

在 **SSH 接入 → 在线连接**中断开自己的连接。管理员可在 **SSH 服务 → 全部连接**管理所有连接。更新服务设置或轮换服务端密钥会断开已有连接。轮换后请先通过可信控制台核对新指纹，再更新本地信任记录。吊销公钥、失去终端权限或通道身份改变时，相关连接会关闭。默认空闲超时 30 分钟，每人最多 20 条连接。查看操作审计时可选择来源 **SSH 服务**。

迁移 018 将所有现有账号的 SSH 接入设为关闭并清除 SSH 会话。回退到旧版本前先关闭 SSH 服务，旧版本不识别该开关。

迁移 014 和 015 新增登录公钥、服务设置和有时限的连接记录，保留原有资产授权。回退前先关闭监听，恢复配套的 Panel 版本和数据库备份，重新启用前核对备份后吊销的公钥。
