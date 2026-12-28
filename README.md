<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="assets/brand/opscairn-b/png/dark/opscairn-horizontal-800.png">
    <img src="assets/brand/opscairn-b/png/light/opscairn-horizontal-800.png" width="300" alt="OpsCairn">
  </picture>
</h1>

<p align="center">
  Operate your infrastructure, with AI by your side.
</p>

<p align="center">
  <a href="https://github.com/naluoxi/opscairn/releases"><img alt="Latest release" src="https://img.shields.io/github/v/release/naluoxi/opscairn"></a>
  <a href="LICENSE"><img alt="MIT license" src="https://img.shields.io/badge/license-MIT-blue"></a>
  <a href="https://github.com/naluoxi/opscairn/pkgs/container/opscairn"><img alt="GHCR" src="https://img.shields.io/badge/GHCR-24292F?logo=github&logoColor=white"></a>
  <a href="https://hub.docker.com/r/naluoxi/opscairn"><img alt="Docker Hub" src="https://img.shields.io/badge/Docker%20Hub-2496ED?logo=docker&logoColor=white"></a>
</p>

<p align="center">
  English · <a href="README.zh-CN.md">简体中文</a>
</p>

## What is OpsCairn?

OpsCairn brings server management, database operations, and AI-assisted troubleshooting together in a single self-hosted console.

Monitor your servers, access remote terminals and desktops, manage files and containers, and work with databases, all from your browser.

The built-in AI assistant works alongside you, using the same host and database tools to investigate issues and carry out operations. Bring your own AI models, stay in control of what the assistant can access and execute, and follow its actions directly in the conversation.

You can also connect [Codex, Claude Code, Antigravity, OpenCode or Cursor](docs/mcp.md) to OpsCairn to investigate alerts, inspect logs and query databases from your preferred AI client.

## What’s new in v0.4.0

- **Connect from your terminal.** Enable the [SSH server](docs/ssh-gateway.md), sign in with OpenSSH and search for a host. Choose its Agent or a saved SSH connection. Use the full login to run commands, transfer files and forward ports.
- **Register resources with AI.** After setting up a database, administrators can ask the [built-in assistant](docs/ai.md#register-resources-as-an-administrator) or an [MCP client](docs/mcp.md#register-resources-as-an-administrator) to add the connection and install a driver. The built-in assistant asks you to approve each change.
- **Organize your hosts and databases.** Drag rows in Assets to set your workspace order. The dashboard lists online hosts first and keeps your order within each status.
- **Follow an operation from request to result.** Related events share one [audit entry](docs/operations.md#audit-log). Open its timeline to review requests, approvals and outcomes.

Already running OpsCairn? Read the [upgrade guide](docs/operations.md#upgrade) first. This release rewrites the audit table and removes the MCP web tools. The SSH server starts disabled.

<a id="quick-start"></a>

## Installation

> [!WARNING]
> OpsCairn is an early-stage project. Start in a homelab or an isolated test environment. We do not recommend using it in production or to manage critical systems without a thorough code review and deployment validation.

You need an x86-64 or ARM64 Linux host with Docker Engine, Docker Compose v2 or later, curl and OpenSSL. Run the following on that host, with `PANEL_IP` set to its LAN address:

```sh
mkdir opscairn && cd opscairn
curl -fsSL -o compose.yaml \
  https://raw.githubusercontent.com/naluoxi/opscairn/v0.4.0/deploy/compose.yaml

PANEL_IP=192.168.1.20
(
  set -eC   # never overwrite an existing .env or config.yaml
  umask 077
  cat > .env <<EOF
OPSCAIRN_IMAGE=ghcr.io/naluoxi/opscairn:v0.4.0
OPSCAIRN_LAN_IP=$PANEL_IP
DATABASE_PASSWORD=$(openssl rand -hex 32)
CREDENTIALS_MASTER_KEY=$(openssl rand -base64 32)
EOF
  cat > config.yaml <<EOF
agent:
  listen: "127.0.0.1:9090"
  tls_sans: ["$PANEL_IP"]
enrollment:
  public_url: "http://$PANEL_IP:8080"
  agent_endpoint: "$PANEL_IP:9091"
database:
  name: opscairn
  user: opscairn
personal_space:
  enabled: true  # Optional. Omit this section to leave personal space off.
EOF
)

docker compose up -d
curl -fsS -w '\n' --retry 30 --retry-delay 2 --retry-all-errors "http://$PANEL_IP:8080/api/healthz"
docker compose logs controlplane | grep -A1 admin
```

The last command prints the initial password for `admin`. Open `http://<PANEL_IP>:8080` and sign in. Then:

1. Add a host under **Assets**, open its **Agent** tab and run the generated command on that host.
2. Add a model under **Settings → AI model**.
3. Ask the **AI assistant** when the host last reported, and expand the tool call to see what it checked.

Back up `.env` to a location outside the Panel host. Without the original `CREDENTIALS_MASTER_KEY`, the Panel cannot decrypt the credentials it stores. The [installation guide](docs/install.md) explains each step and covers building from source and offline installation.

The Panel runs as a single container, serves the console and API, and stores its data in PostgreSQL. Agents connect out to the Panel over mutual TLS; hosts without an Agent can also be managed over SSH. The [Agent guide](docs/agents.md) covers seven platform combinations across Linux, macOS and Windows.

## Screenshots

![Dashboard showing asset status, network traffic, traffic rankings and monitoring alerts](docs/assets/en/monitoring.webp)

<table>
  <tr>
    <td width="50%"><img src="docs/assets/en/ai-assistant.webp" alt="The AI assistant identifies two orders placed after the reporting cutoff"></td>
    <td width="50%"><img src="docs/assets/en/ssh-tui.png" alt="OpenSSH connection menu with bookshop-api selected"></td>
  </tr>
</table>

<table>
  <tr>
    <td width="50%"><img src="docs/assets/en/host.webp" alt="Host details with system information and resource history"></td>
    <td width="50%"><img src="docs/assets/en/database.webp" alt="Database workspace with a query, its results and Copilot"></td>
  </tr>
</table>

## Documentation

More features include alerts, access control and auditing, and nine interface languages; see the guides below.

| Guide | Covers |
| --- | --- |
| [Installation](docs/install.md) | Docker Compose setup, the first host, building from source, offline installs |
| [Agents](docs/agents.md) | Platforms, install, update, retire, uninstall, files and logs |
| [AI assistant](docs/ai.md) | Models, what the provider receives, execution modes, memory |
| [External AI clients](docs/mcp.md) | MCP setup prompt, OAuth, permissions and the operations Skill |
| [Hosts and remote access](docs/hosts.md) | Monitoring, alerts, status page, terminals, files, desktops, Docker, gateways |
| [SSH access](docs/ssh-gateway.md) | OpenSSH menu, login protection, certificates, file transfers and port forwarding |
| [Database workspace](docs/databases.md) | Connections, drivers, access levels, transactions |
| [Configuration](docs/configuration.md) | Settings, secrets, [enabling personal space](docs/configuration.md#enable-personal-space), using an existing PostgreSQL server |
| [HTTPS and reverse proxies](docs/reverse-proxy.md) | NGINX for the console and for Agents, passkeys, GitHub sign-in |
| [Operations](docs/operations.md) | Backup, restore, upgrades, troubleshooting |

## Contributing

Bug reports and pull requests are welcome. [CONTRIBUTING.md](CONTRIBUTING.md) explains how to set up a development environment and what a good report includes. Please report security issues privately as described in [SECURITY.md](SECURITY.md).

OpsCairn is released under the [MIT License](LICENSE). Third-party components shipped in the image, the console and the Agents keep their own licenses; see [THIRD_PARTY.md](THIRD_PARTY.md).

OpsCairn uses [Apache Guacamole](https://guacamole.apache.org/) for RDP, [noVNC](https://novnc.com/) for VNC and [pgvector](https://github.com/pgvector/pgvector) for semantic memory search. The multi-host monitoring view was inspired by [Komari](https://github.com/komari-monitor/komari).
