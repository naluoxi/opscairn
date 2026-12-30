# Configuration

[Docs](README.md) · [简体中文](zh-CN/configuration.md)

The Panel reads `/etc/opscairn/config.yaml`, which the Compose file mounts read-only from `./config.yaml`. Many settings can also be set through an environment variable, which takes precedence over the file. Secrets can only come from the environment. [config.example.yaml](../config.example.yaml) lists every key.

## Secrets

| Variable | What it is |
| --- | --- |
| `DATABASE_PASSWORD` | Password of the Panel's PostgreSQL account |
| `CREDENTIALS_MASTER_KEY` | A random 32-byte key, Base64-encoded. Generate it with `openssl rand -base64 32`. It encrypts every secret the Panel stores: SSH, database and desktop passwords, model and other API keys, proxy passwords, the webhook token, TOTP secrets and AI conversation records. Without the original key, none of them can be decrypted. |

## Settings

| Key | Environment variable | Default | Notes |
| --- | --- | --- | --- |
| `server.addr` | `SERVER_ADDR` | `:8080` | HTTP listener for the console, the API and Agent public CA |
| `server.trusted_proxies` | | `[]` | Proxy IP addresses or CIDRs trusted to supply `X-Forwarded-For` for authentication rate limiting. An empty list uses the TCP peer address. |
| `agent.tls_listen` | | `:9091` | Agent connections over mutual TLS |
| `agent.tls_sans` | | `["localhost", "127.0.0.1"]` | IP addresses and DNS names in the Panel's TLS certificate. List every address Agents use to reach the Panel. |
| `agent.listen` | `AGENT_LISTEN` | `127.0.0.1:9090` | Plaintext Agent listener for local development. An explicit `:9090` still listens on all interfaces. Set an empty string to disable it. |
| `agent.online_threshold_seconds` | | `30` | Time without a heartbeat before a host shows as offline |
| `enrollment.agent_endpoint` | `ENROLLMENT_AGENT_ENDPOINT` | | The `host:port` Agents connect to. Required to install Agents from the console. |
| `enrollment.public_url` | `ENROLLMENT_PUBLIC_URL` | The address the browser uses | Panel URL for CA retrieval and development scripts |
| `enrollment.artifacts_dir` | `ENROLLMENT_ARTIFACTS_DIR` | `/var/lib/opscairn/cache/agents` | Remote update cache root under the workspace data directory, with one subdirectory per release tag |
| `enrollment.token_ttl_hours` | `ENROLLMENT_TOKEN_TTL_HOURS` | `24` | How long an install command stays valid |
| `auth.cookie_secure` | `AUTH_COOKIE_SECURE` | `false` | Set to `true` when the console is served over HTTPS |
| `auth.session_ttl_hours` | | `72` | Sign-in session lifetime |
| `database.host` | `DATABASE_HOST` | `127.0.0.1` | |
| `database.port` | `DATABASE_PORT` | `5432` | |
| `database.name`, `database.user` | `DATABASE_NAME`, `DATABASE_USER` | | Required |
| `database.sslmode` | | `disable` | `disable`, `require`, `verify-ca` or `verify-full` |
| `workspace.data_dir` | `WORKSPACE_DATA_DIR` | `/var/lib/opscairn` in the image | Downloaded JDBC drivers and other Panel files |
| `rdp.enabled` | `RDP_ENABLED` | `false` | Browser RDP through the bundled guacd |
| `personal_space.enabled` | `PERSONAL_SPACE_ENABLED` | `false` | Per-user file space on the Panel's volume |
| `personal_space.default_capacity_bytes` | `PERSONAL_SPACE_DEFAULT_CAPACITY_BYTES` | 10 GiB | Used until a quota is saved under **Settings → Personal space** |
| `ai_execution.library_dir` | `AI_LIBRARY_DIR` | `/var/lib/opscairn/ai-library` | Dedicated persistent directory for encrypted AI library files |
| `ai_execution.shell_max_duration` | `AI_EXECUTION_SHELL_MAX_DURATION` | `24h` | Longest time an AI command can run |
| `server.access_log_all` | `SERVER_ACCESS_LOG_ALL` | `false` | Log every HTTP request instead of only errors and slow requests |

`auth.disabled` (`AUTH_DISABLED`) lets every request through without signing in. It exists for local development; never turn it on for a Panel that other people can reach.

Passkeys and GitHub sign-in are set up in the console under **Settings → Sign-in authentication configuration**, not in this file. See [HTTPS and reverse proxies](reverse-proxy.md#passkeys-and-github-sign-in).

## Enable personal space

Personal space is off by default. To enable it on an existing installation, add or update this top-level section in the `config.yaml` next to `compose.yaml`.

```yaml
personal_space:
  enabled: true
```

From that directory, run `docker compose restart controlplane`. Sign in and open **Personal space** to see your files. Administrators can adjust the default quota under **Settings → Personal space**.

## Use an existing PostgreSQL server

The Panel needs PostgreSQL 14 or later; it is tested with 17.

1. Create an empty database and an account that owns it. The Panel creates and upgrades its own schema at startup and does not need superuser rights. The pgvector extension is optional.
2. In `compose.yaml`, remove the `postgres` service, the `depends_on` block under `controlplane` and the `db-data` volume. Change `DATABASE_HOST` to your server's address.
3. Put the account's password in `.env` as `DATABASE_PASSWORD`. In `config.yaml`, set `name` and `user` under `database`, plus `port` if it is not 5432.
4. Set `database.sslmode`. To verify the server's certificate, mount the CA certificate into the container and point `PGSSLROOTCERT` at it by adding these lines to the `controlplane` service:

   ```yaml
   services:
     controlplane:
       environment:
         PGSSLROOTCERT: /etc/opscairn/db-ca.pem
       volumes:
         - ./db-ca.pem:/etc/opscairn/db-ca.pem:ro
   ```

5. Start the Panel with `docker compose up -d` and check `/api/healthz`.

Back up that database and install the `vector` extension on that server, not through the Compose stack.
