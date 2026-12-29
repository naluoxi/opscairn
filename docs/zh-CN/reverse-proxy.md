# HTTPS 与反向代理

[文档](README.md) · [English](../reverse-proxy.md)

控制台、API、WebSocket 会话和 Agent 公共 CA均通过 Panel 的 HTTP 端口提供。Agent 连接使用另一个端口上的双向 TLS，这部分流量必须原样转发到 Panel。以下示例使用 NGINX，请将 `panel.example.com` 和 `192.168.1.20` 替换为实际的域名和 Panel 地址。

## 为控制台配置 HTTPS

准备一张浏览器和受管主机都信任的证书，在 `http` 块中加入：

```nginx
map $http_upgrade $connection_upgrade {
    default upgrade;
    ''      close;
}

server {
    listen 443 ssl;
    server_name panel.example.com;

    ssl_certificate     /etc/nginx/tls/panel.fullchain.pem;
    ssl_certificate_key /etc/nginx/tls/panel.key;

    client_max_body_size 0;        # 上传大小由 Panel 自行限制
    proxy_request_buffering off;   # 直接转发大文件，不先写入磁盘

    location / {
        proxy_pass http://192.168.1.20:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $http_host;
        proxy_set_header X-Forwarded-For $remote_addr;
        proxy_set_header Upgrade $http_upgrade;
        proxy_set_header Connection $connection_upgrade;
        proxy_buffering off;
        proxy_read_timeout 1h;
    }
}
```

- `Host` 请求头必须原样传给 Panel，Panel 会检查每个请求的 `Origin` 是否与其一致。
- 终端、远程桌面和数据库会话使用 WebSocket，需要设置 `Upgrade` 和 `Connection` 请求头。关闭缓冲并延长读取超时，可以避免 AI 的流式回复和空闲会话被中断。
- 控制台必须部署在域名的根路径下，不支持子路径。

在 `config.yaml` 中将 `auth.cookie_secure` 设为 `true`，并将 `enrollment.public_url` 改为 HTTPS 地址。也可以删除 `public_url`，此时 Panel 使用浏览器访问时的地址。然后重载 NGINX、重启 Panel 并检查结果：

```sh
sudo nginx -t && sudo systemctl reload nginx
docker compose restart controlplane
curl -fsS https://panel.example.com/api/healthz
```

认证限流允许每个地址每 5 分钟请求 120 次。默认情况下，同一代理后的客户端共用额度。如需按客户端分别计数，在 `config.yaml` 中填写 Panel 实际看到的代理源 IP，然后重启 Panel。下例假设 NGINX 从 `192.0.2.10` 连接。

```yaml
server:
  trusted_proxies: ["192.0.2.10"]
```

上面的 NGINX 示例会用连接它的客户端地址覆盖 `X-Forwarded-For`。列表只应包含由你管理的代理 IP 或代理专用 CIDR。对端不在列表内或未提供有效转发地址时，Panel 按 TCP 对端地址计数。

## 添加到主屏幕

在 iPhone 上用 Safari 打开控制台，选择**分享 → 添加到主屏幕**。如果看到**作为网页 App 打开**，请开启它。旧图标如果仍打开之前保存的页面，请删除旧图标并重新添加。

控制台从 `/` 启动，按登录状态进入登录页或仪表盘。如果单独托管前端，请确保 `/manifest.webmanifest` 返回 `application/manifest+json`，`/apple-touch-icon.png` 和 `/icons/` 下的图标返回 PNG。避免这些请求回退到 `index.html`。

## MCP 服务发现

上面的整站反代已覆盖 [MCP 授权](mcp.md)。如果 NGINX 单独托管前端，请保留 `/api/` 反代，在同一个 `server` 块中加入以下两个精确匹配。三处均需原样保留 Host 及端口。避免发现请求落入前端路由回退而返回 HTML。其他 `/.well-known/` 路径仍可用于 ACME 等服务。

```nginx
location = /.well-known/oauth-protected-resource/api/mcp {
    proxy_pass http://192.168.1.20:8080;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-For $remote_addr;
}

location = /.well-known/oauth-authorization-server {
    proxy_pass http://192.168.1.20:8080;
    proxy_set_header Host $http_host;
    proxy_set_header X-Forwarded-For $remote_addr;
}
```

启用后，两个路径都应返回 JSON。检查资源地址是否以 `/api/mcp` 结尾，签发方地址是否与 Panel 对外地址一致。所有 OAuth 业务接口均在 `/api/oauth/` 下。代理的访问日志应省略查询参数，避免记录授权请求。

## Passkey 与 GitHub 登录

两者都需要 HTTPS 和 `auth.cookie_secure: true`，由管理员在**设置 → 登录认证配置**中设置。

- **Passkey**：RP ID 为控制台的域名，例如 `panel.example.com`；Origin 为对应的 HTTPS 地址，例如 `https://panel.example.com`。
- **GitHub**：创建 GitHub OAuth App，回调地址设为 `https://panel.example.com/api/auth/github/callback`。用户需要先在**设置 → 账号安全**中**绑定 GitHub**，之后才能使用 GitHub 登录。

登录或操作需要验证本人身份时，弹窗会自动唤起当前站点可用的已注册 Passkey。你可以重试，也可以选择**使用验证码**切换到 TOTP。只有 TOTP 可用时，直接输入六位验证码。未启用 MFA 的用户使用当前密码确认受保护的操作。

| 操作 | 何时需要验证 |
| --- | --- |
| 管理员保存登录认证配置、重置其他普通用户的 MFA，或用户重命名自己的 Passkey | 同一登录会话内成功使用 Passkey 或 TOTP 后，15 分钟内可复用，包括登录时完成的验证。执行操作不会延长窗口。使用密码时每次都要验证。 |
| 绑定或解绑 GitHub、修改登录名 | 每次重新验证。绑定时先在 OpsCairn 验证，再跳转到 GitHub。 |
| 修改自己的密码 | 每次都要输入当前密码。已启用 MFA 时，还须使用 Passkey 或 TOTP 验证一次。 |
| 管理员重置他人密码 | 每次都要用管理员本人的 Passkey 或 TOTP 验证。管理员未启用 MFA 时，验证管理员本人的当前密码。重置另一位管理员的密码同样适用。 |
| 添加或撤销 Passkey | 第一把须使用已绑定的 TOTP 验证。添加后续密钥时，先用已有 Passkey 或 TOTP 验证本人，再注册新密钥。撤销也要当场验证，密钥丢失后仍可使用 TOTP。 |
| 修改个人昵称 | 使用当前登录会话即可。 |

启用 TOTP 时，先输入当前密码，再输入新验证器生成的验证码。关闭 TOTP 时，须先撤销所有 Passkey，再输入当前 TOTP 验证码。

## 通过代理转发 Agent 连接

局域网内的 Agent 可以继续直接连接 `192.168.1.20:9091`。对于外部的 Agent，代理需要进行四层 TCP 转发，不能终止 TLS，因为 Panel 需要自行校验每个 Agent 的客户端证书。以下配置需要 NGINX 的 `stream` 模块，并写在 `nginx.conf` 的顶层：

```nginx
stream {
    server {
        listen 19091;
        proxy_pass 192.168.1.20:9091;
        proxy_connect_timeout 5s;
        proxy_timeout 1h;
    }
}
```

将 `enrollment.agent_endpoint` 设为这些 Agent 使用的地址，例如 `agent.example.com:19091`，将 `agent.example.com` 加入 `agent.tls_sans`，然后重启 Panel。新生成的安装命令会使用新地址。已安装的 Agent 仍连接原地址，因此原地址需要保持可达并保留在 `tls_sans` 中，或者[重新注册这些 Agent](agents.md#修改-panel-地址)。
