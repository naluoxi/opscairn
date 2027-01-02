# OpsCairn documentation

[Project home](../README.md) · [简体中文](zh-CN/README.md)

Upgrading from v0.4.0 or a v0.5.0 release candidate? Check [storage and Sandbox requirements](operations.md#upgrade) before changing the image tag.

Start with [Installation](install.md) to set up the Panel and connect your first host. You can configure a model for the [built-in assistant](ai.md) or [connect an external AI client](mcp.md) over MCP.

| Guide | Covers |
| --- | --- |
| [Installation](install.md) | Docker Compose setup, the first host, building from source, offline installs |
| [Agents](agents.md) | Supported platforms, install, update, retire, uninstall, files and logs |
| [AI assistant](ai.md) | Models and caching, file library, background tasks, approvals and memory |
| [AI Workspace](ai-workspace.md) | Optional Sandbox node, Docker or Kubernetes, network isolation and workspace management |
| [External AI clients](mcp.md) | MCP settings, OAuth grants, scopes and revocation |
| [Hosts and remote access](hosts.md) | Monitoring, alerts, the public status page, terminals, files, desktops, Docker, gateways, personal space |
| [SSH access](ssh-gateway.md) | Interactive menu, public keys, temporary certificates, login protection, commands, file transfers and forwarding |
| [Database workspace](databases.md) | Connections and drivers, access levels, transactions, the assistant and SQL |
| [Configuration](configuration.md) | Settings and environment variables, secrets, using an existing PostgreSQL server |
| [HTTPS and reverse proxies](reverse-proxy.md) | NGINX for the console and for Agent connections, passkeys, GitHub sign-in |
| [Operations](operations.md) | Audit timeline, backups, restores, upgrades, troubleshooting |

## How the pieces fit

- The **Panel** is a single container. It serves the web console and API, keeps its data in its own PostgreSQL database and calls the model providers you configure.
- An **Agent** runs on each managed host and connects out to the Panel over mutual TLS. It reports metrics and carries terminal sessions, file transfers and approved commands.
- Hosts without an Agent can be managed over **SSH**. Application **databases** are added as separate connections, each with its own account.

To change the code or report a problem, see [CONTRIBUTING.md](../CONTRIBUTING.md).
