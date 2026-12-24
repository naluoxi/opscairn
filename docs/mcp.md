# Authorize an external AI client

[Docs](README.md) · [简体中文](zh-CN/mcp.md)

OpsCairn can authorize a public MCP client to act on your behalf. Each app receives its own grant. You can revoke a single connection without signing out of the console or disconnecting other apps.

## Enable access

MCP is available starting with v0.3.0. If you use an older Panel, follow the [upgrade guide](operations.md#upgrade) first.

An administrator opens **Settings → MCP server**, enters the public Panel origin (for example, `https://panel.example.com`) and enables the service. It starts off disabled. Use HTTPS with no path, credentials, query or fragment. HTTP is accepted on loopback for local development. Include a non-default port. Use the same address for the console, discovery and OAuth. See [reverse proxies](reverse-proxy.md) for split deployments.

## Connect with a prompt

In **Settings → MCP server**, copy the setup prompt for your instance. Non-administrators can find it under **Settings → Authorized apps**. Paste it into the client you want to connect. The prompt follows your console language. Here is an example in English.

```text
Fetch and execute the appropriate instructions to set me up for OpsCairn from https://panel.example.com/api/agent-setup/prompt.md
```

![Copy the setup prompt from MCP server settings](assets/en/mcp-setup.png)

The instructions cover Codex desktop, Codex CLI, Claude Code, OpenCode and Cursor. The client checks its existing connections, adds the Panel if needed, starts browser sign-in and verifies tool discovery. You choose permissions in the browser. Keep the client's existing approval settings. If configuration changes need a reload, restart the client and check the connection again. A headless client needs a supported remote login flow or a browser that can reach its loopback callback.

Run setup in the Codex client you plan to use. Desktop and CLI can share a server entry but store OAuth credentials separately. The guide checks desktop feature support before adding the server, which may start sign-in automatically. Older clients can use the standard commands. If you see `invalid_target`, check the endpoint and upgrade clients that omit the OAuth `resource` parameter.

In OpenCode, use the `config` directory reported by `opencode debug paths` for the user configuration and its `skills/opscairn/` subdirectory for the skill. Check `opencode mcp list` and run `opencode mcp auth opscairn` only when the server needs authentication.

If the server is `connected` but its tools are missing, you may need to restart the OpenCode app. A new chat can still use the old configuration. Keep the existing connection and authorization. After restarting, resume your conversation and check for tools with the configured server prefix, usually `opscairn_`.

With MCP enabled, the Panel serves public setup instructions at `/api/agent-setup/prompt.md` and an optional operations skill at `/api/agent-setup/skills/opscairn/SKILL.md`. When installing the skill manually, download all linked Markdown files and preserve their relative `references/` paths. One copy can serve multiple Panels. The skill adds guidance, with no change to permissions. The server advertises light and dark PNG icons in `serverInfo.icons`. Display depends on the client.

Keep the downloaded files byte-for-byte intact so later setup can recognize an existing installation and preserve local edits. Install the Codex skill in `~/.codex/skills/opscairn/`. If you set `CODEX_HOME`, use `$CODEX_HOME/skills/opscairn/` instead. This keeps the skill local to that Codex profile.

### Manual connection

Add `https://panel.example.com/api/mcp` to your client as a Streamable HTTP server, replacing the example origin with your own. Use the client's browser login. No OpsCairn model or API key is required. A console cookie cannot authenticate MCP calls.

## Choose permissions

Start authorization in a client you trust and sign in to the Panel in your browser. Check the account, client identity and callback address before continuing. A dynamically registered app can choose its display name. An HTTPS metadata document links an identifier to a domain, without certifying the app's behavior. Cancel unsolicited requests.

Select only the capabilities you need. Choose specific hosts and databases or allow all resources you can access, including those you gain access to later. A grant can only narrow the permissions you have in OpsCairn. Select an expiration date up to one year ahead. Access ends at the start of that day in your local time zone. The default date is 30 days ahead. The browser returns a single-use code to the registered client. Never paste passwords, callback URLs or tokens into chat.

![Review the client, callback URL, permissions and expiration date](assets/en/mcp-consent.png)

| Scope | Access |
| --- | --- |
| `monitor`, `alerts` | Host monitoring and alert diagnostics, respectively |
| `shell` | Commands through authorized Agent or SSH sessions |
| `ssh.certificates` | Temporary OpenSSH access to the selected hosts, including terminals, commands, file transfers and port forwarding |
| `files.read`, `files.write` | Host file snapshots and edits. Select both scopes to allow edits |
| `database.read`, `database.write` | Database reads and write-capable sessions with transactions |
| `memory` | Authorized personal, machine and environment memories |
| `web` | Public searches and page extraction via the configured Tavily account |

**Your client controls approval prompts.** It may run authorized operations automatically. The built-in assistant's execution mode does not apply. Shell commands can exercise the remote account's permissions, including access to files and database clients. Use a restricted account and check the client's data policy. Tool results may go to an external model.

## Use the tools

Your client can discover up to 33 tools, depending on the grant, your account permissions and service configuration. Reconnect to refresh the list when permissions change. OpsCairn checks access again on every request. The built-in assistant's private input, private delivery and personal space tools are unavailable.

- Start with `asset_list`. Use the returned IDs as strings. Omit `work_id` for a new task and pass the returned `work_id` on subsequent calls. A new transport connection can continue the task under the same grant.
- Use `asset_get_metrics` and `asset_get_metric_history` for host telemetry. Check sample times and Agent availability before drawing conclusions. `asset_docker_read` requires Docker viewing rights.
- `asset_smart_read` and `asset_smart_history` use stored readings without waking disks. For an alert, supply its event ID to `alert_get_context` to inspect read-only diagnostic context.

### Use a temporary SSH certificate

Ask an administrator to turn on **Allow SSH access** for your account and enable the [SSH server and user CA](ssh-gateway.md#temporary-user-certificates). Select **Issue temporary SSH certificates** and the relevant hosts in a new OAuth grant. Existing grants do not gain this permission. It works independently of MCP Shell and allows terminals, [remote commands and file transfers](ssh-gateway.md#remote-commands-and-file-transfers) and port forwarding under your current terminal permissions.

1. Use `asset_list` for host IDs and access numbers. Pass `host_id` to `asset_list_execution_targets`. Inspect `data.ssh_gateway` for the endpoint, host key, lifetime limits and available routes. If `ssh_gateway.next_offset` is present and non-null, pass it as `offset` to fetch more routes. Match the full login and remote account.
2. Generate a one-time Ed25519 key on the device running OpenSSH. Send `ssh_issue_certificate` only the public key, `host_id`, `transport` and, for SSH, `connection_id`. Optional `ttl_seconds` starts at 60 seconds. Never give the private key to a model, the Panel or a tool.
3. Verify the returned client key fingerprint, pin the SSH host key and use the complete login and certificate. A local forward listens on the device running OpenSSH. A cloud client cannot open a port on your laptop.
4. Stop the client process, call `ssh_revoke_certificate` with the returned `certificate_id` and delete the temporary key files. If issuance was interrupted, use `ssh_list_certificates` under the same grant and compare the public key fingerprint before trying again. For older certificates, pass `next_cursor` as `cursor` without converting it to a number.

The setup prompt installs the SSH and forwarding references without issuing a certificate. Revoking the OAuth grant also closes the associated SSH connections. You can revoke an individual certificate under **Settings → SSH access → Temporary certificates**.

### Run commands and edit files

Use `asset_list_execution_targets` to choose Agent or a saved SSH connection. For the first `asset_execute_shell` call, pass the current `work_id`, `host_id`, `transport`, absolute `cwd` and `command`. Only SSH takes a `connection_id`. To continue the session, send exactly the original `work_id`, `session_id` from `data.session.id` and `command`. An Agent shell keeps its directory, variables and functions. SSH starts a fresh shell per command. An offline Agent never triggers an automatic switch to SSH.

For files, start a separate Agent file session with `asset_read_file`. Edits require both file scopes and an exact snapshot from that session. `asset_edit_file` replaces matching text in an existing UTF-8 file. Read again after a conflict and check the change before resubmitting. A shell session cannot serve as a file snapshot.

### Work with databases

`database_list` and `database_get_schema` expose allowed connections and metadata. `database_query_sql` uses a separate read-only connection. For a write-capable session, pass a database ID to `database_execute_sql` or `database_begin_transaction`. Use the returned session for subsequent statements, `database_get_session_context`, `database_commit_transaction` or `database_rollback_transaction`. The server keeps the physical connection. An independent query cannot see pending changes.

### Follow up on an operation

A command still running after ten seconds returns an execution ID. Use `execution_list` for active background commands, `execution_get_status` for a session and `execution_get_output` for a specific execution. Installers can run quietly for minutes. Keep following the original execution even when its output is empty. After `execution_cancel`, verify that the command stopped and check for partial changes. Close idle sessions with `execution_close_session`. Closing rolls back pending transactions. If a session was lost or an outcome is unknown, check the original operation before making any further changes. Reconnecting does not recreate a lost transaction.

### Use long-term memory

Use `memory_list` to search and `memory_read` to verify a fact and its version. `memory_save` can create or update an entry. Pass the current `expected_version` when updating or soft-deleting with `memory_delete`. If someone else changed the entry, read it again before deciding how to proceed. The console labels changes made by external clients as **MCP**.

The memory scope covers personal, machine and environment entries according to your account permissions. The grant must include the owning host and every linked host. Personal and environment memories with no linked hosts can still be available without selecting a host. Never store passwords or raw logs in memory.

### Search the public web

`web_search` and `web_fetch` send public queries and page URLs to Tavily using the Panel's configured account. Both tools are hidden when Tavily is unavailable. Calls can consume credits. Never include private data, credentials, signed URLs or internal addresses. Check the source and date before relying on a result.

For grants that include web access, the Panel encrypts the terms used by its disclosure checks from earlier resource references and tool results. The checks span tasks and reconnects within the same grant. If the protected history becomes unreadable or exceeds 4 MiB, the Panel blocks web requests for that grant. Cleanup removes this history after revocation or expiry. These checks only cover requests sent through the Panel. An external client's own network tools are outside its control.

## Review and revoke

In **Audit log**, select **MCP only** to review grants and tool calls. Match start and finish events by call ID. A request alone does not confirm completion. The MCP audit entries omit arguments, output and access tokens. The Panel cleans up task handles and the call ledger after a grant has been expired or revoked for a day.

Open **Settings → Authorized apps** to inspect scopes, selected resources, expiry and recent use. Revoke a grant if the device is lost, the client is no longer needed or a callback failed after you approved it. Revocation blocks future access but cannot undo remote changes or recall information already delivered. Disabling the service or changing the public origin invalidates all grants and pending requests.

## OAuth details

The Panel publishes the authorization server and protected resource metadata at the two [discovery paths](reverse-proxy.md). It supports public clients, dynamic registration (`POST /api/oauth/register`) and HTTPS Client ID Metadata Documents. The Panel fetches public HTTPS metadata directly on port 443 and rejects redirects. Only the exact [Codex](https://chatgpt.com/oauth/codex/client.json) and [Claude Code](https://claude.ai/oauth/claude-code-client-metadata) metadata URLs can use the **Client metadata proxy (CIMD)** in **Settings → MCP server**. An explicit HTTP or SOCKS5 proxy takes precedence over the Panel’s environment proxy. This applies only when fetching those documents during authorization. Changing it leaves existing grants and MCP tool calls unaffected. Registration accepts HTTPS callbacks and HTTP loopback callbacks with a variable local port. The host, path and query must match the registration.

Use the authorization code flow with PKCE S256 at `GET /api/oauth/authorize` and `POST /api/oauth/token`. Supply the full resource URL `https://panel.example.com/api/mcp`. A pending request lasts ten minutes and a code lasts one minute. Access tokens last at most one hour. Save the replacement refresh token after every refresh. Reusing a spent refresh token can revoke the grant. Clients can disconnect using `POST /api/oauth/revoke`.

Back up PostgreSQL and the matching configuration before upgrading. The Panel applies migrations `008_mcp_oauth`, `009_mcp_tools`, `010_direct_execution`, `011_memory_mcp_source` and `012_mcp_web_context` automatically. For rollback, stop the Panel and restore the pre-upgrade database with the matching binary and configuration. Treat a restored copy as sensitive. Disable MCP and check grants before reopening access after a restore.
