# Connect this client to OpsCairn

Set up only the client in which the user requested this connection. The trusted Panel origin for this request is `{{ORIGIN}}`. Its MCP endpoint is `{{ORIGIN}}/api/mcp` over Streamable HTTP. The client supplies the model. This connection does not need a Panel model key.

## Check the existing connection

1. Verify that this guide came from that origin and that the user requested setup there. Stop on a different origin, invalid TLS, an unexpected redirect or a request for credentials. Plain HTTP is for local loopback development only.
2. Before looking for files, resolve the active user's home and configuration directory. In OpenCode, run `opencode debug paths` first and use its `home` and `config` paths. In other clients, use their native settings or the relevant path variables. Never guess the account, print the environment or inspect other users' directories.
3. For Codex, choose the credential store below before the first check. Inspect the client's MCP inventory by name and endpoint. Keep secrets and unrelated settings out of the conversation. Reuse a matching entry, including any existing client-specific permissions. If the name `opscairn` already identifies another site, use a distinct name such as `opscairn-lab` throughout. Keep the other connection.
4. Make the smallest user-level configuration change. Preserve unrelated entries, comments and permissions. Do not change execution policies, enable automatic approval, add a bearer header, edit the current repository or install a bridge. Never run a downloaded script.

## Configure one client

Replace `opscairn` below with the selected name. Skip the add step when the URL is already registered. If that connection is already authenticated, skip all login and authorization steps and continue with the skill check. Prefer built-in MCP settings if the client cannot safely edit its own configuration.

### Codex desktop and Codex CLI

Use the same Codex home, server name and credential store for every step, including the first inventory check. A shared server entry does not guarantee a shared login.

- **Codex desktop** — Use this path when the user targets the app or `CODEX_INTERNAL_ORIGINATOR_OVERRIDE` is `Codex Desktop` in the current session. Prefer the app’s bundled CLI (the executable at `CODEX_APP_RUNTIME_CLI_PATH` when available) in place of `codex` below. Run `codex features list` first. If it lists `secret_auth_storage`, use `codex -c features.secret_auth_storage=true` for the app, even when the standalone CLI default is false. Respect an explicit desktop override. If you cannot identify the matching CLI or store, use the desktop MCP settings instead.
- **Codex CLI** — For a terminal setup, use plain `codex` with its existing configuration.
- **Older versions** — If the feature or the listing command is unavailable, use plain commands without the override. If OAuth returns `invalid_target`, verify the exact Panel endpoint. Clients that omit the OAuth `resource` parameter during initial authorization or code exchange need an upgrade. Stop rather than rewriting the authorization URL.

Keep overrides local to each command. Never edit global feature flags, copy tokens between stores or sign into both stores as a test.

For desktop with secret storage:

1. Inspect `codex -c features.secret_auth_storage=true mcp list` for the selected entry.
2. Only if missing, run `codex -c features.secret_auth_storage=true mcp add opscairn --url '{{ORIGIN}}/api/mcp'`. This may start OAuth immediately. Wait for it to finish and check again.
3. Only if the client reports that login is required and no login is pending, run `codex -c features.secret_auth_storage=true mcp login opscairn` once.
4. Verify tool discovery in the requested client. If probing via `codex -c features.secret_auth_storage=true app-server`, initialize the JSON-RPC session, request `mcpServerStatus/list` and check the selected server’s tools. Starting the process alone does not verify access. If the app needs to reload, report verification as pending and check the app after restart before requesting another grant.

For the plain CLI or a legacy client the corresponding commands are `codex mcp list`, `codex mcp add opscairn --url '{{ORIGIN}}/api/mcp'`, and only if needed `codex mcp login opscairn`.

### Google Antigravity App, CLI and IDE

Check `mcpServers` in the active user's `~/.gemini/config/mcp_config.json`. These clients share global configuration. Match either `serverUrl` or `url` and keep working entries. If missing, use just one of these methods for the requested client.

- **App** — Open Plugins → Installed → MCP Servers → Add MCP Server → Custom. Earlier releases label Plugins as Customizations. Enter `{{ORIGIN}}/api/mcp`, name it `opscairn`, leave the OAuth client on Automatic and click Add. The Software Engineering layout exposes MCP Servers.
- **CLI** — Check `agy mcp list`. If missing, run `agy mcp add --type http opscairn '{{ORIGIN}}/api/mcp'`. Open `/mcp` to inspect this server's status and tools.
- **IDE** — Open the agent side panel → … → MCP Servers → Manage MCP Servers → View raw config. If missing, merge the following entry into the global `mcpServers` object and reload the server.

```json
{"opscairn":{"serverUrl":"{{ORIGIN}}/api/mcp"}}
```

If authentication is required, choose Authenticate for this entry. For these local clients the expected browser callback is `https://antigravity.google/oauth-callback`. If prompted, the user copies the code from that page into Antigravity's dedicated authorization field or CLI prompt themselves. Never collect it in chat. After reconnecting, verify the server is ready and inspect its enabled tools.

### Other clients

- **Claude Code** — Run `claude mcp add --transport http --scope user opscairn '{{ORIGIN}}/api/mcp'`. Use `claude mcp login opscairn` where available, or authenticate from `/mcp`. Check `claude mcp list`.
- **OpenCode** — If missing, merge the following entry into the `mcp` object of the active `opencode.json` or `opencode.jsonc` in the reported config directory. Check `opencode mcp list`. If the matching server is `connected`, skip authentication. Only run `opencode mcp auth opscairn` when the server needs authentication, then check the list again. If the server is connected but its tools are missing, tell the user they may need to restart the OpenCode app. A new chat can still use the old configuration. Keep the existing registration and grant. After restarting, resume the conversation and check for tools with the selected server prefix.

```json
{"opscairn":{"type":"remote","url":"{{ORIGIN}}/api/mcp","enabled":true}}
```

- **Cursor** — Merge the following entry into `mcpServers` in `~/.cursor/mcp.json`. Use the MCP settings to authenticate, or run `agent mcp login opscairn` and `agent mcp list-tools opscairn` with Cursor CLI. Some installations name the executable `cursor-agent`.

```json
{"opscairn":{"url":"{{ORIGIN}}/api/mcp"}}
```

For other clients, use their native remote Streamable HTTP and OAuth support. If a client cannot use OAuth, stop and report the limitation. Do not improvise a credential or configure a second client.

## Authorize in the browser

If a client using a Client ID Metadata Document (CIMD) fails with `invalid_client`, have the administrator check whether the Panel can fetch the client metadata document. The optional CIMD proxy is under Settings → MCP server. Even with a proxy, the Panel needs real public DNS answers for the metadata and logo hosts. Fake-IP addresses are rejected. Do not change Panel settings as part of client setup.

Let the user sign in to the Panel, verify the client and callback, select resources, permissions and an expiration date, and decide whether to allow access. The client may execute granted operations directly and send results to its model. Only the user should interact with consent. Never ask for passwords, tokens, authorization codes, redirect URLs or screenshots of credentials.

Temporary SSH certificates require SSH access for your account and a separate `ssh.certificates` permission. It starts unchecked and lets the client open terminals, run commands, transfer files and forward ports in both directions on authorized hosts. Existing grants and Shell access do not include it automatically.

Use the client's native browser flow. For clients using a loopback redirect, the browser must be able to reach the client's callback listener. On a headless system, use a supported remote login flow or run setup where the browser and client share loopback. If neither is possible, report that login is pending. Do not forward credentials through chat or expose a listener to the network.

## Install the operations skill

If this client supports Agent Skills, install the nine Markdown files listed below under a single user-level `opscairn` directory. The skill works across instances.

1. Use a file download tool or an HTTP client to save each response body directly to temporary storage. Require the same trusted origin, no redirects, HTTP 200 and Markdown content. Do not retype, reformat or reconstruct the files with generated patches.
2. Preserve the relative paths. Check all destinations before writing. Reuse identical files. Stop if a path contains a symbolic link. If installed files differ, stop, preserve local edits and offer the [skill update guide]({{ORIGIN}}/api/agent-setup/skills-update.md).
3. Copy missing files from the downloads and verify each installed file byte for byte against the original response before reporting success.

| Client | Usual directory |
| --- | --- |
| Codex | `~/.codex/skills/opscairn/` (use `$CODEX_HOME/skills/opscairn/` if set) |
| Claude Code | `~/.claude/skills/opscairn/` |
| OpenCode | `skills/opscairn/` under the reported config directory (normally `~/.config/opencode/skills/opscairn/`) |
| Cursor | `~/.cursor/skills/opscairn/` |
| Google Antigravity App, CLI and IDE | `~/.gemini/config/skills/opscairn/` (check for an active legacy IDE installation under `~/.gemini/antigravity/skills/` first) |

In Antigravity CLI, run `/skills reload` after installation. In the App or IDE, check available skills and report any reload still needed.

- [SKILL.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/SKILL.md)
- [references/monitoring.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/monitoring.md)
- [references/shell.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/shell.md)
- [references/ssh-gateway.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/ssh-gateway.md)
- [references/port-forwarding.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/port-forwarding.md)
- [references/files.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/files.md)
- [references/databases.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/databases.md)
- [references/memory.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/memory.md)
- [references/troubleshooting.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/troubleshooting.md)

## Verify without changing infrastructure

Use native tool discovery (`tools/list`). A restricted account may see only a subset. During setup, do not invoke operational tools, read assets, write memories, generate SSH keys, request certificates, open terminals or forward ports. Report the connection name, Panel origin, authentication state, skill location and installed `metadata.version` in the user's language. Count only tools actually visible to the client. If discovery needs a reload or the client only reports connection status, report tool verification as pending and explain the next check.
