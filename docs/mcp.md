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

The instructions cover Codex desktop, Codex CLI, Claude Code, OpenCode, Cursor and Google Antigravity. The client checks its existing connections, adds the Panel if needed, starts browser sign-in and verifies tool discovery. You choose permissions in the browser. Keep the client's existing approval settings. If configuration changes need a reload, restart the client and check the connection again. A headless client needs a supported remote login flow or a browser that can reach its loopback callback.

Run setup in the Codex client you plan to use. Desktop and CLI can share a server entry but store OAuth credentials separately. The guide checks desktop feature support before adding the server, which may start sign-in automatically. Older clients can use the standard commands. If you see `invalid_target`, check the endpoint and confirm the client sends the full `resource` in both authorization and code exchange. A refresh may omit it. If supplied, it must still match the original endpoint.

In OpenCode, use the `config` directory reported by `opencode debug paths` for the user configuration and its `skills/opscairn/` subdirectory for the skill. Check `opencode mcp list` and run `opencode mcp auth opscairn` only when the server needs authentication.

If the server is `connected` but its tools are missing, you may need to restart the OpenCode app. A new chat can still use the old configuration. Keep the existing connection and authorization. After restarting, resume your conversation and check for tools with the configured server prefix, usually `opscairn_`.

In Google Antigravity, check `mcpServers` in `~/.gemini/config/mcp_config.json` before adding a connection. In the App, use Plugins → Installed → MCP Servers → Add MCP Server → Custom and leave OAuth on Automatic. In the CLI, use `agy mcp add --type http opscairn https://panel.example.com/api/mcp` and check `/mcp`. In the IDE, use Manage MCP Servers → View raw config and set `opscairn.serverUrl` under `mcpServers`. If the browser displays a code, enter it yourself in the client's dedicated authorization prompt. Keep it out of chat.

With MCP enabled, the Panel serves public setup instructions at `/api/agent-setup/prompt.md` and an optional operations skill at `/api/agent-setup/skills/opscairn/SKILL.md`. When installing the skill manually, download all linked Markdown files and preserve their relative `references/` paths. One copy can serve multiple Panels. The skill adds guidance, with no change to permissions. The server advertises light and dark PNG icons in `serverInfo.icons`. Display depends on the client.

Keep the downloaded files byte-for-byte intact so later setup can recognize an existing installation and preserve local edits. Install the Codex skill in `~/.codex/skills/opscairn/`. If you set `CODEX_HOME`, use `$CODEX_HOME/skills/opscairn/` instead. This keeps the skill local to that Codex profile.

### Update the operations skill

Select **Update Skills** beside the setup prompt and send the prompt to the connected client. The guide at `/api/agent-setup/skills-update.md` covers all nine files, including installations without a version. It calls for backups before replacing changed files, confirmation for local edits and rollback if verification fails. The existing OAuth grant stays in place. Antigravity uses `~/.gemini/config/skills/opscairn/` by default. Run `/skills reload` in its CLI.

The installed skill records its own version in `metadata.version` in `SKILL.md`. At MCP initialization, `serverInfo.version` reports the server build. The server's `instructions` include that build, the available skill version and the update URL. The two versions are independent. Clients that expose these instructions to the model can offer an optional update.

With the skill loaded and memory access granted, the assistant loads all accessible personal memories on first operational use per identity and conversation. Each task starts with relevant environment and machine searches. The assistant follows related services and assets as it discovers them. Before finishing, it favors updating existing entries with verified, lasting findings and correcting stale information. Read-only tasks and requests to avoid retention skip writes.

### Manual connection

Add `https://panel.example.com/api/mcp` to your client as a Streamable HTTP server, replacing the example origin with your own. Use the client's browser login. No OpsCairn model or API key is required. A console cookie cannot authenticate MCP calls.

## Choose permissions

Start authorization in a client you trust and sign in to the Panel in your browser. Check the account, client identity and callback address before continuing. A dynamically registered app can choose its display name. An HTTPS metadata document links an identifier to a domain, without certifying the app's behavior. Cancel unsolicited requests.

The consent page lists all supported permissions with none selected by default. Select only the capabilities you need. Choose specific hosts and databases or allow all resources you can access, including those you gain access to later. A grant can only narrow the permissions you have in OpsCairn. Choose 30, 90 or 180 days or one year from today, or pick a date up to one year ahead. Access ends at the start of that day in your local time zone. The default date is 30 days ahead. The browser returns a single-use code to the registered client. Never paste passwords, callback URLs or tokens into chat.

![Review the client, callback URL, permissions and expiration date](assets/en/mcp-consent.png)

| Scope | Access |
| --- | --- |
| `monitor`, `alerts` | Host monitoring and alert diagnostics, respectively |
| `shell` | Commands through authorized Agent or SSH sessions |
| `ssh.certificates` | Temporary OpenSSH access to the selected hosts, including terminals, commands, file transfers and port forwarding |
| `files.read`, `files.write` | Host file snapshots and edits. Select both scopes to allow edits |
| `database.read`, `database.write` | Database reads and write-capable sessions with transactions |
| `assets.create` | Administrators only. Add hosts and save and test SSH connections on authorized hosts, including new password credentials |
| `credentials.manage` | Administrators only. List credential metadata, generate SSH keys, read public keys and use managed SSH keys with `assets.create` |
| `database.create` | Administrators only. Inspect drivers, install catalog JDBC drivers on the Panel and add and test database connections |
| `memory` | Authorized personal, machine and environment memories |

**Your client controls approval prompts.** It may run authorized operations automatically. The built-in assistant's execution mode does not apply. Shell commands can exercise the remote account's permissions, including access to files and database clients. Use a restricted account and check the client's data policy. Tool results may go to an external model.

## Use the tools

Your client can discover up to 39 tools, depending on the grant, your account permissions and service configuration. Reconnect to refresh the list when permissions change. OpsCairn checks access again on every request. The built-in assistant's private input, private delivery and personal space tools are unavailable.

- Start with `asset_list`. Use the returned IDs as strings. Omit `work_id` for a new task and pass the returned `work_id` on subsequent calls. A new transport connection can continue the task under the same grant.
- Use `asset_get_metrics` and `asset_get_metric_history` for host telemetry. Check sample times and Agent availability before drawing conclusions. `asset_docker_read` requires Docker viewing rights.
- `asset_smart_read` and `asset_smart_history` use stored readings without waking disks. For an alert, supply its event ID to `alert_get_context` to inspect read-only diagnostic context.

### Register resources as an administrator

Existing grants do not gain these scopes on upgrade. Edit permissions in **Settings → Authorized apps**. Creation grants no Shell or SQL execution rights. A host or direct database connection can be added without selecting existing resources. SSH connections and gateways require the corresponding host. For a limited grant, select new resources explicitly before accessing them.

- After provisioning a lasting service, the assistant can offer to register it. Explicitly authorize the target, account, credential storage and connection test. Key generation, public key deployment and driver installation also need consent. You can approve the named steps together. Per-action confirmation depends on the external client.
- `asset_create` adds a host. With a known username and password, `asset_add_ssh_connection` creates a managed password credential named after the host. Renaming it keeps the connection intact. Removing the connection leaves the credential available. External clients may retain tool arguments. Avoid sharing passwords in chat. Finish in the Panel if the client lacks credentials.
- `credential_list` lists metadata only. `credential_generate_ssh_key` creates an Ed25519 or RSA 4096 key pair. The Panel encrypts the private key without an extra passphrase. `credential_get_public_key` retrieves the public key and fingerprint. Only managed SSH private keys can be referenced by `credential_id` and the credential determines the account.
- Inspect `database_list_drivers` before using `database_install_driver` with a catalog ID or registering an existing database with `database_create_connection`. Check the saved ID separately from `test_status`. Investigate a failed test before making further changes.

### Use a temporary SSH certificate

Ask an administrator to turn on **Allow SSH access** for your account and enable the [SSH server and user CA](ssh-gateway.md#temporary-user-certificates). Select **Issue temporary SSH certificates** and the relevant hosts during initial consent or under **Settings → Authorized apps → Edit permissions**. It works independently of MCP Shell and allows terminals, [remote commands and file transfers](ssh-gateway.md#remote-commands-and-file-transfers) and port forwarding under your current terminal permissions.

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

## Manage authorizations

In **Audit log**, select **MCP only** to review grants and tool calls. Match start and finish events by call ID. A request alone does not confirm completion. The MCP audit entries omit arguments, output and access tokens. The Panel cleans up task handles and the call ledger after a grant has been expired or revoked for a day.

When granting access, you can enter a private note of up to 64 characters to distinguish devices using the same client. The note stays in your account and is never sent to the client. In **Settings → Authorized apps**, click the note or pencil to add, edit or clear it without reauthorizing.

Expand a card to see the client ID, scopes, resources, grant date, most recent use and expiration. A badge marks grants expiring within seven days. After the client exchanges the authorization code for tokens, two more actions are available.

- **Edit permissions** lets you add or remove permissions, change the selection of hosts and databases, or allow all resources. If all resources were selected, adding a resource type prompts you to select the range again. Changes apply to the next request, even with an existing token. Reconnect if the client caches its tool list. SSH certificates outside the new range are revoked and their connections close. Restoring access requires issuing new certificates.
- **Renew** extends an active grant. As with initial authorization, presets count from today. Pick a date later than the current expiration and at most one year ahead. Renewal extends the active refresh token and leaves existing access token and SSH certificate deadlines unchanged. Expired or revoked grants require a new authorization.

Revoke a grant if the device is lost, the client is no longer needed or a callback failed after you approved it. Revocation blocks future access but cannot undo remote changes or recall information already delivered. Disabling the service or changing the public origin invalidates all grants and pending requests.

## OAuth details

The Panel publishes authorization server and protected resource metadata at the two [discovery paths](reverse-proxy.md). It supports public clients, dynamic registration (`POST /api/oauth/register`) and HTTPS Client ID Metadata Documents (CIMD). Registration accepts HTTPS callbacks and HTTP loopback callbacks with a variable local port. The host, path and query must match the registration.

**Settings → MCP server → Client metadata and logo proxy (CIMD)** applies to all eligible clients. An explicit HTTP or SOCKS5 proxy takes precedence. Otherwise the Panel checks `HTTPS_PROXY` and `NO_PROXY` against the original hostname. It connects directly only when no proxy is selected. Proxy failures do not trigger direct retries. Changing this setting leaves grants and MCP tools unaffected.

The Panel resolves destination names locally for both direct and proxied requests. All returned addresses must be permitted public IPs. The connection uses a validated IP with the original hostname for certificate verification. Only HTTPS on port 443 is supported and redirects are rejected. Networks using Fake-IP need to supply real public DNS answers to the Panel for both metadata and logo hosts.

The consent page and authorized apps load logos from the Panel's own origin. The Panel decodes images and caches PNGs per client. Missing, unsupported or unavailable images fall back to a generic icon without interrupting authorization. Clients supply their own artwork. Check the client ID and requested permissions.

Use the authorization code flow with PKCE S256 at `GET /api/oauth/authorize` and `POST /api/oauth/token`. Supply the full resource URL `https://panel.example.com/api/mcp`. A pending request lasts ten minutes and a code lasts one minute. Access tokens last at most one hour. Save the replacement refresh token after every refresh. Reusing a spent refresh token can revoke the grant. Clients can disconnect using `POST /api/oauth/revoke`.

During authorization, code exchange and refresh, the Panel checks only the syntax of the client’s `scope` parameter. Requested scope names neither limit the consent page nor grant access. Token responses report the user’s current approved scopes in `scope`, even if the client requested fewer.

Back up PostgreSQL and the matching configuration before upgrading. The Panel runs migrations at startup. `019_mcp_grant_note` adds an empty note to existing grants. `020_retire_mcp_web` removes `web` from mixed grants while preserving other permissions, resource selections and valid tokens. It revokes web-only grants and drops the MCP-only `mcp_web_contexts` table and its protected terms. The built-in assistant retains web search, page extraction and disclosure checks. Refresh tool discovery or reconnect if the client still lists retired tools.

If a migration fails, that step rolls back. Fix the cause and restart the Panel to retry. For rollback, stop the Panel and restore the pre-upgrade database with the matching binary and configuration. Treat a restored copy as sensitive. Disable MCP and check grants before reopening access after a restore.
