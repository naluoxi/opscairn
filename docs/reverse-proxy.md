# HTTPS and reverse proxies

[Docs](README.md) · [简体中文](zh-CN/reverse-proxy.md)

The console, the API, WebSocket sessions and the Agent public CA all go through the Panel's HTTP port. Agent connections use a separate port with mutual TLS, and that traffic has to reach the Panel untouched. The examples below use NGINX. Replace `panel.example.com` and `192.168.1.20` with your domain and the Panel's address.

## Serve the console over HTTPS

Use a certificate that both browsers and managed hosts trust, and put this in the `http` context:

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

    client_max_body_size 0;        # the Panel enforces its own upload limits
    proxy_request_buffering off;   # stream large uploads instead of spooling them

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

- `Host` has to reach the Panel unchanged, because the Panel checks that each request's `Origin` matches it.
- Terminal, desktop and database sessions use WebSockets, which need the upgrade headers. Turning off buffering and raising the read timeout keeps streamed AI replies and idle sessions working.
- Serve the console at the root of its domain. It cannot run under a subpath.

In `config.yaml`, set `auth.cookie_secure: true` and change `enrollment.public_url` to the HTTPS address. You can also remove `public_url`; the Panel then uses the address the browser connects to. Reload NGINX, restart the Panel and check the result:

```sh
sudo nginx -t && sudo systemctl reload nginx
docker compose restart controlplane
curl -fsS https://panel.example.com/api/healthz
```

Authentication rate limiting allows 120 requests per address every 5 minutes. By default, all clients behind the same proxy share its limit. To count each client separately, add the proxy's source IP as seen by the Panel to `config.yaml` and restart the Panel. This example trusts an NGINX proxy at `192.0.2.10`.

```yaml
server:
  trusted_proxies: ["192.0.2.10"]
```

The NGINX example overwrites `X-Forwarded-For` with the connecting client's address. List only proxy IPs or CIDRs you control. The Panel uses the TCP peer address when the peer is outside this list or supplies no usable forwarding address.

## Add to Home Screen

On iPhone, open the console in Safari and choose **Share → Add to Home Screen**. Turn on **Open as Web App** if shown. If an existing icon still opens the previously saved page, remove the icon and add it again.

The console starts at `/` and opens the login page or dashboard depending on your session. If you serve the frontend separately, serve `/manifest.webmanifest` as `application/manifest+json` and `/apple-touch-icon.png` and the icons under `/icons/` as PNG files. Keep these requests out of the `index.html` fallback.

## MCP discovery

The whole-site proxy above already forwards [MCP authorization](mcp.md). When NGINX serves the console separately, keep the existing `/api/` proxy and add these two exact matches inside the same `server` block. Preserve the Host header including any port on all three routes. A generic SPA fallback would return HTML to the OAuth client. Leave other `/.well-known/` paths available for ACME and other services.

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

When enabled, both endpoints should return JSON. Check that the resource ends in `/api/mcp` and the issuer matches the public Panel origin. OAuth operations use `/api/oauth/`. Omit query strings from proxy access logs to protect authorization requests.

## Passkeys and GitHub sign-in

Both need HTTPS and `auth.cookie_secure: true`. An admin configures them under **Settings → Sign-in authentication configuration**.

- **Passkeys:** the RP ID is the console's domain, such as `panel.example.com`, and the origin is its HTTPS address, `https://panel.example.com`.
- **GitHub:** create a GitHub OAuth app with the callback URL `https://panel.example.com/api/auth/github/callback`. Each user then links their GitHub account under **Settings → Account security** before signing in with it.

When a sign-in or account action asks you to verify your identity, the dialog automatically prompts for an enrolled passkey that works on the current site. You can retry or select **Use a verification code** to use TOTP. If only TOTP is available, enter the six-digit code. Accounts without MFA confirm protected actions with their current password.

| Action | When verification is required |
| --- | --- |
| Save sign-in configuration, reset another regular user's MFA (administrators), or rename your own passkey | A successful passkey or TOTP verification in the same login session is valid for 15 minutes, including verification at sign-in. Using the window does not extend it. Password confirmations apply to one action only. |
| Link or unlink GitHub, or change your sign-in name | Verify each change. For linking, verify in OpsCairn before continuing to GitHub. |
| Change your password | Enter your current password every time. If MFA is enabled, also verify once with a passkey or TOTP. |
| Reset another user's password as an administrator | Verify each reset with your own passkey or TOTP, or your current password if you have no MFA. This also applies when the other user is an administrator. |
| Add or revoke a passkey | The first passkey requires an enrolled TOTP authenticator. For subsequent keys, verify with an existing passkey or TOTP before registering the new key. Revocation requires fresh verification, and TOTP works if you have lost the key. |
| Change your nickname | Your signed-in session is sufficient. |

To enable TOTP, enter your current password and confirm a code generated by the new authenticator. To turn TOTP off, revoke your passkeys first and enter a current TOTP code.

## Agents behind a proxy

Agents on your LAN can keep connecting to `192.168.1.20:9091` directly. For Agents elsewhere, forward the TCP connection without terminating TLS, because the Panel verifies each Agent's client certificate itself. This needs the NGINX `stream` module and goes at the top level of `nginx.conf`:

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

Set `enrollment.agent_endpoint` to the address those Agents should use, such as `agent.example.com:19091`, and add `agent.example.com` to `agent.tls_sans`. Restart the Panel. New install commands use the new endpoint. Agents installed earlier keep their old one, so keep it reachable and in `tls_sans`, or [enroll them again](agents.md#changing-the-panels-address).
