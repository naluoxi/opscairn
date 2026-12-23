# Authorize an external AI client

[Docs](README.md) · [简体中文](zh-CN/mcp.md)

OpsCairn can authorize a public MCP client to act on your behalf. Each app receives its own grant. You can revoke a single connection without signing out of the console or disconnecting other apps.

## Enable access

An administrator opens **Settings → MCP server**, enters the public Panel origin (for example, `https://panel.example.com`) and enables the service. It starts off disabled. Use HTTPS with no path, credentials, query or fragment. HTTP is accepted on loopback for local development. Include a non-default port. Use the same address for the console, discovery and OAuth. See [reverse proxies](reverse-proxy.md) for split deployments.

Add `https://panel.example.com/api/mcp` to your client as a Streamable HTTP server, replacing the example origin with your own. Use the client's browser login. No OpsCairn model or API key is required. A console cookie cannot authenticate MCP calls.

## Choose permissions

Start authorization in a client you trust and sign in to the Panel in your browser. Check the account, client identity and callback address before continuing. A dynamically registered app can choose its display name. An HTTPS metadata document links an identifier to a domain, without certifying the app's behavior. Cancel unsolicited requests.

Select only the capabilities you need. Choose specific hosts and databases or allow all resources you can access, including those you gain access to later. A grant can only narrow the permissions you have in OpsCairn. Select an expiration date up to one year ahead. Access ends at the start of that day in your local time zone. The default date is 30 days ahead. The browser returns a single-use code to the registered client. Never paste passwords, callback URLs or tokens into chat.

| Scope | Access |
| --- | --- |
| `monitor`, `alerts` | Host monitoring and alert diagnostics, respectively |
| `shell` | Commands through authorized Agent or SSH sessions |
| `files.read`, `files.write` | Host file snapshots and edits |
| `database.read`, `database.write` | Database reads and write-capable sessions with transactions |
| `memory` | Authorized personal, machine and environment memories |
| `web` | Public searches and page extraction via the configured Tavily account |

**Your client controls approval prompts.** It may run authorized operations automatically. The built-in assistant's execution mode does not apply. Shell commands can exercise the remote account's permissions, including access to files and database clients. Use a restricted account and check the client's data policy. Tool results may go to an external model.

## Use the tools

Your client discovers the tools available to your grant and account. Reconnect to refresh the list when permissions change. OpsCairn checks access again on every request. The built-in assistant's private input, private delivery and personal space tools are unavailable.

- Start with `asset_list`. Use the returned IDs as strings. Omit `work_id` for a new task and pass the returned `work_id` on subsequent calls. A new transport connection can continue the task under the same grant.
- Use `asset_get_metrics` and `asset_get_metric_history` for host telemetry. Check sample times and Agent availability before drawing conclusions. `asset_docker_read` requires Docker viewing rights.
- `asset_smart_read` and `asset_smart_history` use stored readings without waking disks. For an alert, supply its event ID to `alert_get_context` to inspect read-only diagnostic context.

## Review and revoke

In **Audit log**, select **MCP only** to review grants and tool calls. Match start and finish events by call ID. A request alone does not confirm completion. The MCP audit entries omit arguments, output and access tokens. The Panel cleans up task handles and the call ledger after a grant has been expired or revoked for a day.

Open **Settings → Authorized apps** to inspect scopes, selected resources, expiry and recent use. Revoke a grant if the device is lost, the client is no longer needed or a callback failed after you approved it. Revocation blocks future access but cannot undo remote changes or recall information already delivered. Disabling the service or changing the public origin invalidates all grants and pending requests.

## OAuth details

The Panel publishes the authorization server and protected resource metadata at the two [discovery paths](reverse-proxy.md). It supports public clients, dynamic registration (`POST /api/oauth/register`) and HTTPS Client ID Metadata Documents. The Panel fetches public HTTPS metadata directly on port 443 and rejects redirects. Only the exact [Codex](https://chatgpt.com/oauth/codex/client.json) and [Claude Code](https://claude.ai/oauth/claude-code-client-metadata) metadata URLs also support the Panel's standard HTTPS proxy. Registration accepts HTTPS callbacks and HTTP loopback callbacks with a variable local port. The host, path and query must match the registration.

Use the authorization code flow with PKCE S256 at `GET /api/oauth/authorize` and `POST /api/oauth/token`. Supply the full resource URL `https://panel.example.com/api/mcp`. A pending request lasts ten minutes and a code lasts one minute. Access tokens last at most one hour. Save the replacement refresh token after every refresh. Reusing a spent refresh token can revoke the grant. Clients can disconnect using `POST /api/oauth/revoke`.

Back up PostgreSQL and the matching configuration before upgrading. The Panel applies migrations `008_mcp_oauth` and `009_mcp_tools` automatically. For rollback, stop the Panel and restore the pre-upgrade database with the matching binary and configuration. Treat a restored copy as sensitive. Disable MCP and check grants before reopening access after a restore.
