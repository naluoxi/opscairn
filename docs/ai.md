# AI assistant

[Docs](README.md) · [简体中文](zh-CN/ai.md)

The **AI assistant** page is for investigations that span hosts and databases. **Copilot** sits next to a terminal or SQL editor: select some output or a query, press Ctrl+Shift+L (⌘+Shift+L on macOS) and ask about it. Both use the same models, tools and permissions.

![The assistant uses a read-only SQL query to identify two orders placed after the reporting cutoff](assets/en/ai-assistant.webp)

On the desktop AI assistant page, the message box grows to three lines before it starts scrolling. Links in replies open in a new tab. Code blocks show the language specified by the model and highlight supported languages once the reply finishes. Use the copy icon at the top right to copy the original code.

## Connect a model

An administrator adds models under **Settings → AI model**. Each model needs:

- the API type: OpenAI Chat Completions, OpenAI Responses or Anthropic Messages;
- the base URL, the model ID and an API key;
- optionally, its context size, reasoning options, image input support and an HTTP or SOCKS5 proxy.

Choose a model that supports tool calls. Users pick the model, and the reasoning effort where the model offers one, in the message box. The same settings page has a **Review model** card for the **Approve for me** mode, and a field for a Tavily API key that turns on web search.

Web search accepts `site:` filters for a public website or directory, such as `site:github.com/RROrg/rr DSM`. The Panel checks the full query, including the site and path, before sending it to Tavily. If it blocks the query, the tool can report a broad category such as a local path, a non-public address, credentials or protected context without echoing the matched content.

### Tool availability and conversation history

For a given Panel tool version, the chat catalog stays fixed across users, execution modes and Workspace availability. Seeing a tool does not grant access. Panel checks permissions, resource state, workflow scope and required approvals at execution. A disconnected Workspace reports `workspace_unavailable`. It cannot redirect a task to a managed host. Alert diagnostics and legacy conversation versions keep their own contracts. Credentials and registration still require administrator privileges where applicable.

Web results stay in the original tool history. Answers may cite an earlier source ID from the same conversation. Compaction can remove evidence from model context without removing saved citations from the UI. Search again if fresh evidence is needed. Background snapshots describe the state when observed. An interrupted operation may have taken effect even without a recorded result.

### Diagnosing prompt cache use

In **AI Models**, enable **Conversation cache key** for Responses or Chat Completions if your provider needs a stable `prompt_cache_key` to reuse a prefix. The setting is off by default. Each account, configured model ID and conversation gets a distinct key that stays the same across devices and Panel restarts. Compare cache reads on subsequent turns to check the effect.

For Responses, **Cache lifetime** uses the provider default unless you select `30m` or `12h`. Choose a duration only if the endpoint supports `prompt_cache_options.ttl`. Longer lifetimes may increase cache write charges. Lifetime, keys and breakpoints are independent settings.

For Responses, turn on **Explicit cache breakpoints** only if its endpoint supports both `prompt_cache_options` and `prompt_cache_breakpoint`. The setting is off by default for new and existing models. When enabled (`cache_mode: responses-explicit`), Panel keeps implicit caching and marks user text in up to three recent turns.

Panel logs one `ai.provider.request` event per chat or compaction attempt. Compare the conversation, turn, request number, keyed fingerprints, breakpoint positions and `first_change` with the reported token counts. Positions start at one and ignore moving cache annotations. These are local comparisons, not provider hit traces. Panel keeps up to 2,048 item fingerprints for the latest request in each of up to 128 conversations in memory. Restarting clears comparisons and rotates the fingerprint key. Log retention follows the deployment's log policy. The event excludes message content, file contents, arguments and credentials. Panel has no configured model prices, so `estimated_usd` is `unknown`. Use provider bills for actual charges.

## What the provider receives

The model provider receives the user's messages and attachments, part of the user's personal memory, and the results of the tools the assistant calls, such as file contents, command output and query rows. Ordinary tool results can include sensitive values. OpsCairn does not mask them based on column names or text patterns. Choose a provider permitted to process this data. Store connection passwords in credentials or database connections.

The main model receives passwords and tokens you paste into chat verbatim. Conversation history may be used to generate titles and summaries or sent to a model you switch to. Credentials in commands may also appear in approval details and logs on the target host. The independent reviewer may also receive relevant user messages, operation arguments and transaction history. Check that both providers are suitable for this data. The assistant avoids asking for plaintext credentials. When you supply them for a specific purpose, it can use them within your permissions and selected execution mode.

Agent private delivery keeps a generated credential out of both models during delivery. Pasting a credential into chat does not enable private delivery. A later authorized file read, command or database query can still return the stored value to the model.

## Private input

To use an existing username and password, token or API key, choose **+ → Private input** in a new chat or workspace Copilot. Select the asset, enter the purpose and credentials, then choose **Attach**. Describe your task and send the message. If the assistant opens a form, choose **Fill in** or **Cancel**. Both models can see the target, purpose and command text, including any literal values in scripts or SQL. Put values only in the credential fields. Each field accepts up to 16 KiB of nonempty text without NUL characters.

- You need Agent terminal access and an online Linux or macOS Agent with private input support. Upgrade older Agents. SSH and Windows are unsupported.
- Input stays encrypted for 30 minutes. Reuse requires the same login, conversation, target Agent and purpose. Refreshing the page or restarting Panel does not extend the lifetime. **Detach** removes the reference from your draft. **Revoke** blocks future use but cannot recall values already delivered. A replacement gets a new reference and cannot inherit an earlier approval.
- Submitting the form does not approve a command. Execution follows the current turn’s approval mode. Both models receive only the reference and necessary metadata during delivery. An isolated child process receives the values through environment variables. Standard output, standard error and file descriptor 3 output are discarded. Check the command and its destination. The delivery guarantee does not cover data the target program later saves or sends elsewhere.

## Execution modes

Choose a mode in the message box. A change takes effect on the next turn.

| Mode | What happens |
| --- | --- |
| **Request approval** (default) | Shell commands, SQL executed in a database session and file edits wait for you to approve or reject them. |
| **Approve for me** | The review model checks each request. It approves routine ones and sends risky or unclear ones to you with its reasoning. Without a review model, every request comes to you. |
| **Full access permission** | The assistant runs commands and SQL directly with the target account's permissions. You confirm once when you turn it on. |

In every mode the assistant can only reach the hosts and databases your account has been granted, and its actions are recorded in the audit log.

Shell commands follow the selected mode even when they only read files with `cat` or `grep`. An assignment such as `TOKEN=example` in a regular command or its reason, or a reference to an application’s `.env.example`, does not by itself block the request. Check the target and the full command before approving.

The Agent file reader can open authorized application configuration files such as `.env.example` without a separate approval. Edits follow the selected mode. The model provider receives the file contents, including any passwords or tokens in the file. The tool accepts regular UTF-8 files up to 16 KiB. If the file changes after a read, read it again and check the proposed edit.

![A command waiting for approval, with Deny and Allow once buttons](assets/en/ai-approval.webp)

## AI Workspace

If an administrator has [connected a Sandbox node](ai-workspace.md), ask the assistant in a new conversation to process a file, run a Python script or prepare a download. Check that the target is **AI Workspace** before approving. Shell commands, writes, edits and file transfers follow the conversation’s execution mode. Reading, listing and searching Workspace files do not require separate approval. Use the background task controls to check output or stop a command. After a Workspace tool runs, the assistant cannot switch to a managed asset within the same turn. Send a separate message for work on an asset.

Each conversation has its own directory. The first Workspace tool starts the container. Only files in `/workspace` persist after idle reclamation, including virtual environments created there. Package downloads depend on the administrator’s network rules. Conversation deletion schedules removal of the volume. Administrators can also set an inactive volume retention period.

Once created, open the [workspace](ai-workspace.md#manage-workspaces) from the chat toolbar to browse and download files, pin a volume, release a container or delete a volume. Pins protect data from automatic and bulk deletion. Deleting a chat with a pinned volume requires a second confirmation.

Approve access before importing a personal space file. You can also import files referenced in this conversation. Export to a new personal space path or deliver to the library. Workspace text tools retain their 2 MiB limit.

## AI file library

Open **File library** in the AI sidebar to manage your uploads and AI deliveries across conversations. Neither personal space nor Sandbox is required. Search by filename, filter by source, download, delete in batches or follow the conversation title back to the message. Select files and choose **Add to chat** to reuse them without uploading again. The assistant can import only files referenced in the current conversation.

Choose, drop or paste up to 16 files per message. Review logs and configuration files for sensitive information before sending.

- UTF-8 text up to 16 KiB is sent in full. Longer files contribute their first 2 KiB, ending at a complete character. All text attachments share a 64 KiB budget per message.
- Vision models receive up to four eligible PNG, JPEG or WebP images of up to 10 MiB each. Other images and binary files contribute only their name, size, media type and file ID.
- Delivery does not automatically send file contents to the model. Explicitly attaching a file again applies the rules above. Deletion cannot retract content already sent to the model.
- In interactive chats, specify a [managed host](hosts.md) and path to upload an attachment or retrieve a file. These transfers work over Agent or SFTP without Workspace and follow asset permissions and approval rules.

Administrators can change the file limit (default 1 GiB), per-user quota (default 10 GiB) and retention period under **Settings → AI file library**. Uploads and deliveries share one quota independent of personal space. Reducing the quota keeps existing files. Completed uploads remain available for reuse or deletion if message submission fails.

Retention defaults to 0 days, meaning no expiration. Enabling expiration starts the clock for existing files. New files age from creation. Deleting a conversation removes only files without other references. Explicit deletion or expiration invalidates the file in every conversation and leaves a placeholder.

## Working with the assistant

On phones, use the menu button at the top left for the main navigation. Tap **Chats** beside it to switch conversations. You can also swipe right in the chat to open the conversation list and swipe right again in the list to open the main navigation.

- **Across devices.** Open the same conversation on your phone and computer with the same account. Messages, replies, approvals and background tasks sync automatically. Drafts stay local. Either device can approve, inspect output or stop a task. Each action checks the current login and resource permissions.
- **Long commands.** The assistant can start builds and monitoring jobs in the background immediately. By default, foreground commands move to the background after five minutes and have a 24-hour execution limit. The assistant can check available output without waiting and resume analysis when the job finishes.
- **Switching devices.** The same conversation retains its Agent Shell and database connection. After ten idle minutes the Shell expires. Verify the directory and environment on a new connection. Shell variables are lost. Check uncertain outcomes before repeating any operation.
- **Messages during a turn.** While the assistant works, **Guide** delivers your message after the current tool call and **Queue** sends it when the turn ends.
- **File edits.** The assistant can read and edit files through Linux Agents, which run as root. Each edited file appears in the turn with a diff and an **Undo** button.
- **Long conversations.** In **Settings → AI Models**, set a maximum context size and an automatic compaction threshold (1–99%, default 90%). For example, 65% of 128,000 tokens triggers compaction at 83,200 tokens. A maximum of zero disables threshold-based compaction. Type `/compact` to compact a conversation yourself.
  If the retained input already exceeds a low target, the same turn waits for new context equal to that target or 5% of the window, whichever is smaller, before compacting again. The 90% safety check still applies to early targets.
  The context meter uses the latest valid model report and estimates new messages, tool results and images. After compaction, it immediately shows an estimate until the next model report arrives. When you switch models, OpsCairn adjusts the last valid measurement for changes in replayed history, instructions and tools, then checks the new model’s context limit. If the provider rejects an oversized request before output starts, OpsCairn tries to compact available history and retry the model request once. It does not replay completed tools.
- **Reading earlier messages.** Scroll up to pause automatic following. Select the arrow above the composer to return to the latest message. On desktop, three dots replace the arrow during a reply. Hover to reveal the arrow or click the dots directly. On mobile, the arrow stays visible.

## Register resources as an administrator

Administrators can add hosts, SSH connections and database connections in interactive conversations. After provisioning a lasting service, the assistant can offer to register it. Explicitly authorize credential storage, key generation, public key deployment and driver installation as applicable. You can authorize the named steps together. Each new host, SSH connection, database connection, SSH key pair or driver installation requires you to click **Allow once** on its own approval card, even with **Full access permission** or **Approve for me** selected. Reviewer feedback is advisory. Listing credentials and drivers or reading a public key requires no separate approval.

- SSH passwords become managed credentials named after the host. Refer to a managed SSH private key by credential ID. The Panel generates and encrypts new keys (Ed25519 by default or RSA 4096). Only the public key, fingerprint and credential metadata are returned. Never send private keys in chat.
- If an SSH or database password is missing, enter it privately on the approval card, even in Full Access mode. This input goes only to the Panel and stays out of model context.
- The assistant can inspect drivers and install catalog JDBC drivers with permission. PostgreSQL defaults to the built-in driver. Persistent MySQL and MariaDB sessions need executable JDBC drivers. Oracle requires JDBC. Connections are tested after saving. If a test fails, inspect the saved connection.

## Memory

| Scope | Readable by | Editable by | Typical content |
| --- | --- | --- | --- |
| Personal | Only you | You | Your preferences and habits |
| Machine | Admins, and users who can view the host | Admins | Paths, services and notes about one host |
| Environment | Admins, and the users an entry is shared with | Admins | Facts that span systems, such as which database a service reads from |

Manage entries under **Memory**. The assistant can search and save entries within the same permissions. Each entry records a **Fact**, **Historical conclusion** or **Speculation pending verification**. New and edited entries are limited to 2,048 UTF-8 bytes. Older summaries and bodies appear together. You can still read and restore longer entries in full.

Keyword search works out of the box. For semantic search, enable the `vector` extension in the Panel's database ([see Installation](install.md#next-steps)) and configure an OpenAI-compatible embedding model under **Settings → Memory vector model**. The embedding provider receives the full memory text and your search queries. After upgrading, entries previously indexed only in part are queued for reindexing. Keyword search remains available if the provider rejects a long entry.

## Examples

**Reconcile a sales report.** In the interactive demo, choose **Compare report and orders**. The bookstore’s ledger records 56 books sold, but the report lists 43. The assistant uses read-only queries to find the cutoff (November 29) and the two later orders. Order 1007 accounts for eight books and order 1008 for five. Together they explain the 13-book difference.

**Approve a container restart.** In a fresh demo chat, choose **Request a container restart**. Review the host and command before choosing **Allow once**. The assistant restarts the simulated report worker, checks its health and reads the new log entries to confirm it reconnected to the cache. Choosing **Deny** leaves the container unchanged.

![The assistant verifies the report worker’s health and cache connection after an approved restart](assets/en/ai-restart.webp)

**A Forgejo upgrade.** Asked to upgrade a Forgejo server running in a Proxmox container, the assistant stopped the service, backed up its PostgreSQL database online and took a container backup. It installed the new release after checking its GPG signature, then verified the service state, the version API, the health endpoint, the login page, the database migration version and the runner heartbeat. The output of every command stays in the conversation.
