# Installation

[Docs](README.md) · [简体中文](zh-CN/install.md)

This guide runs the Panel and its PostgreSQL database with Docker Compose on one host, then connects your first host through an Agent.

## Requirements

| Where | What you need |
| --- | --- |
| Panel host | Linux on x86-64 or ARM64 with Docker Engine, Docker Compose v2 or later, curl and OpenSSL, and a fixed LAN address |
| Managed hosts | Linux, macOS or Windows. See [Agents](agents.md) for what each platform needs. |
| Network | Browsers and managed hosts reach the Panel on TCP 8080. Managed hosts also reach TCP 9091. |

Port 8080 serves the console, the API and the Agent public CA over plain HTTP, which is suitable only for a trusted LAN. Port 9091 carries Agent connections over mutual TLS. Before the console is made reachable through a domain or from the internet, put it behind HTTPS as described in [HTTPS and reverse proxies](reverse-proxy.md).

The SSH server is off by default and Compose leaves port `2222` unpublished. To connect from OpenSSH, follow the [SSH setup guide](ssh-gateway.md#enable-the-server).

## 1. Download the Compose file

```sh
mkdir opscairn && cd opscairn
curl -fsSL -o compose.yaml \
  https://raw.githubusercontent.com/naluoxi/opscairn/v0.5.0/deploy/compose.yaml
```

The file defines two services: `postgres`, which is PostgreSQL 17 with the pgvector extension available, and `controlplane`, which is the Panel. Both ports are published only on the address you set in the next step.

## 2. Create `.env` and `config.yaml`

Change `PANEL_IP` to the Panel host's LAN address and run the block in the same directory:

```sh
PANEL_IP=192.168.1.20
(
  set -eC   # never overwrite an existing .env or config.yaml
  umask 077
  cat > .env <<EOF
OPSCAIRN_IMAGE=ghcr.io/naluoxi/opscairn:v0.5.0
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
```

`.env` is read by Docker Compose:

- `OPSCAIRN_IMAGE` is the Panel image. You can also use `naluoxi/opscairn:v0.5.0` from Docker Hub. For an existing deployment, follow the [upgrade guide](operations.md#upgrade).
- `OPSCAIRN_LAN_IP` is the address that ports 8080 and 9091 are published on.
- `DATABASE_PASSWORD` is the password of the Panel's database account.
- `CREDENTIALS_MASTER_KEY` encrypts every secret the Panel stores, from SSH and database passwords to model API keys and TOTP secrets. **Back it up to a location outside the Panel host.** A Panel restored without the original key cannot decrypt them.

`config.yaml` is read by the Panel:

- `agent.tls_sans` lists the addresses in the Panel's TLS certificate. Agents verify that certificate, so it has to include every IP address or DNS name they use to reach the Panel.
- `enrollment.public_url` is the Panel address hosts use to retrieve the public CA. `enrollment.agent_endpoint` is where Agents connect.
- `agent.listen` keeps the plaintext Agent listener, which exists for local development, on the container's loopback interface.
- `personal_space.enabled` gives each user file storage on the Panel. For an existing installation, see [Enable personal space](configuration.md#enable-personal-space).

Because of `set -C`, the block stops instead of overwriting existing files, so running it twice cannot replace your keys. The other settings are described in [Configuration](configuration.md).

## 3. Start the Panel

```sh
docker compose up -d
curl -fsS -w '\n' --retry 30 --retry-delay 2 --retry-all-errors "http://$PANEL_IP:8080/api/healthz"
```

`ok` means the Panel is running and can reach its database. On the first start it creates the database schema and an `admin` account, and prints that account's password once:

```sh
docker compose logs controlplane | grep -A1 admin
```

Open `http://<PANEL_IP>:8080` and sign in as `admin`. Then change the password from the account menu in the top-right corner.

## 4. Connect your first host

1. Open **Assets**, add a host and go to its **Agent** tab.
2. Choose the operating system and generate the install command. Run it on the host, as root or with `sudo` on Linux. The installer verifies the package digest and enrolls the Agent over port 9091. The host downloads both the script and package from [GitHub Releases](agents.md#install).
3. Within a few seconds the host shows as online, and **Dashboard** starts showing its metrics.

If the installer downloads but the host stays offline, check that the host can reach `agent_endpoint` and that this address is listed in `tls_sans`. On Linux, `sudo journalctl -u opscairn-agent -n 50` shows the Agent log.

## Next steps

- Add a model under **Settings → AI model**, then use the [AI assistant](ai.md).
- Put the console behind [HTTPS](reverse-proxy.md) before you expose it beyond your LAN.
- Turn on semantic memory search. The bundled PostgreSQL image includes pgvector. Enable it in the Panel's database, then configure an embedding model under **Settings → Memory vector model**:

  ```sh
  docker compose exec postgres psql -U opscairn -d opscairn -c 'CREATE EXTENSION IF NOT EXISTS vector;'
  ```

- Set up [backups](operations.md#back-up).

## Build the image from source

Build on the Panel host (Linux x86-64 or ARM64) from the repository root. Use `deploy/compose.yaml` from the same checkout so Docker selects the host architecture.

```sh
docker buildx build --load \
  --build-arg SOURCE_REVISION="$(git rev-parse HEAD)" \
  -f deploy/Dockerfile -t opscairn:local .
```

Then set `OPSCAIRN_IMAGE=opscairn:local` in `.env`. `SOURCE_REVISION` must be the full commit hash. Without `--build-arg RELEASE_VERSION=vX.Y.Z`, the build gets a development version (`v0.0.1-dev-` followed by the commit), and Agents installed from a development build are never offered in-place updates.

## Install without internet access

On a machine with internet access, pull and save both images for the target host. For ARM64, replace both occurrences of `linux/amd64` with `linux/arm64`. This prepares the Panel and database only. Agent installation still requires access to the [release files](agents.md#install).

```sh
docker pull --platform linux/amd64 ghcr.io/naluoxi/opscairn:v0.5.0
docker pull --platform linux/amd64 pgvector/pgvector:0.8.7-pg17-bookworm
docker save -o opscairn-images.tar ghcr.io/naluoxi/opscairn:v0.5.0 pgvector/pgvector:0.8.7-pg17-bookworm
```

Copy `opscairn-images.tar` and `compose.yaml` to the Panel host and run `docker image load -i opscairn-images.tar`. Then follow steps 2 and 3, starting the Panel with `docker compose up -d --pull never`.
