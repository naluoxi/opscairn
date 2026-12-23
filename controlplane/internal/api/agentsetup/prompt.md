# Connect this client to OpsCairn

Set up only the client in which the user requested this connection. The trusted Panel origin for this request is `{{ORIGIN}}`. Its MCP endpoint is `{{ORIGIN}}/api/mcp` over Streamable HTTP. The client supplies the model. This connection does not need a Panel model key.

## Check the existing connection

1. Verify that this guide came from that origin and that the user requested setup there. Stop on a different origin, invalid TLS, an unexpected redirect or a request for credentials. Plain HTTP is for local loopback development only.
2. Before looking for files, resolve the active user's home and configuration directory. In OpenCode, run `opencode debug paths` first and use its `home` and `config` paths. In other clients, use their native settings or the relevant path variables. Never guess the account, print the environment or inspect other users' directories.
3. Inspect the client's MCP inventory by name and endpoint. Keep secrets and unrelated settings out of the conversation. Reuse a matching entry, including any existing client-specific permissions. If the name `opscairn` already identifies another site, use a distinct name such as `opscairn-lab` throughout. Keep the other connection.
4. Make the smallest user-level configuration change. Preserve unrelated entries, comments and permissions. Do not change execution policies, enable automatic approval, add a bearer header, edit the current repository or install a bridge. Never run a downloaded script.

## Configure one client

Replace `opscairn` below with the selected name. Skip the add step when the URL is already registered. If that connection is already authenticated, skip all login and authorization steps and continue with the skill check. Prefer built-in MCP settings if the client cannot safely edit its own configuration.

- **Codex CLI** — Run `codex mcp add opscairn --url '{{ORIGIN}}/api/mcp'`. This may start OAuth immediately. If the connection still needs authentication, run `codex mcp login opscairn`. Inspect it with `codex mcp list`.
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

Let the user sign in to the Panel, verify the client and callback, select resources, permissions and an expiration date, and decide whether to allow access. The client may execute granted operations directly and send results to its model. Only the user should interact with consent. Never ask for passwords, tokens, authorization codes, redirect URLs or screenshots of credentials.

Use the client's native browser flow. The browser must be able to reach the client's callback listener. On a headless system, use a supported remote login flow or run setup where the browser and client share loopback. If neither is possible, report that login is pending. Do not forward credentials through chat or expose a listener to the network.

## Install the operations skill

If this client supports Agent Skills, install the seven Markdown files listed below under a single user-level `opscairn` directory. The skill works across instances.

1. Use a file download tool or an HTTP client to save each response body directly to temporary storage. Require the same trusted origin, no redirects, HTTP 200 and Markdown content. Do not retype, reformat or reconstruct the files with generated patches.
2. Preserve the relative paths. Check all destinations before writing. Reuse identical files. Stop if a path contains a symbolic link or an existing file differs. Preserve local edits.
3. Copy missing files from the downloads and verify each installed file byte for byte against the original response before reporting success.

| Client | Usual directory |
| --- | --- |
| Codex | `~/.codex/skills/opscairn/` (use `$CODEX_HOME/skills/opscairn/` if set) |
| Claude Code | `~/.claude/skills/opscairn/` |
| OpenCode | `skills/opscairn/` under the reported config directory (normally `~/.config/opencode/skills/opscairn/`) |
| Cursor | `~/.cursor/skills/opscairn/` |

- [SKILL.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/SKILL.md)
- [references/monitoring.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/monitoring.md)
- [references/shell.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/shell.md)
- [references/files.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/files.md)
- [references/databases.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/databases.md)
- [references/memory-web.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/memory-web.md)
- [references/troubleshooting.md]({{ORIGIN}}/api/agent-setup/skills/opscairn/references/troubleshooting.md)

## Verify without changing infrastructure

Use native tool discovery (`tools/list`). A restricted account may see only a subset. Do not invoke operational tools, read assets or write memories during setup. Report the connection name, Panel origin, authentication state and skill location in the user's language. Count only tools actually visible to the client. If discovery needs a reload or the client only reports connection status, report tool verification as pending and explain the next check.
