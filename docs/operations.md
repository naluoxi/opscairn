# Operations

[Docs](README.md) · [简体中文](zh-CN/operations.md)

Run the commands below in the deployment directory. Docker Compose names containers and volumes after that directory, so starting the stack from a different directory creates a new, empty Panel.

## Monitoring and shutdown

Run one Panel per database. Back up the deployment and stop the old Panel before upgrading. Check the Compose settings for your upgrade path below. Restore the matching backup if you roll back.

Agents sample every three seconds. The Panel shows updates immediately and saves them every minute. Use `docker compose stop controlplane` and allow 45 seconds for pending writes. A forced stop can lose the current minute. During a database outage the Panel buffers up to five minutes of data. Restarting discards unsaved samples.

## Audit log

Administrators can review each operation in a single row. For example, preparing, dispatching, and completing a SQL statement appear together. AI and MCP calls also include approvals and execution events when a reliable ID links them. Open **Details** to see the original events in chronological order. Older events without a reliable ID and login attempts that never established a session stay separate.

Time filters use the last event in each operation. Filtering by resource or action keeps the full timeline available. Pages share a snapshot. Select **Refresh** to see new events and updated results.

The timeline displays AI and MCP tool names in your language. Expand **Technical details** on an event to see its original tool identifier.

![Four events in one MCP call to inspect a container](assets/en/mcp-timeline.png)

When upgrading from database migration 021, the Panel applies 022 to generate audit grouping keys and an index. This locks and rewrites the audit table. Back up first and allow extra time and disk space for large logs. Later starts skip completed migrations. If the migration fails, the transaction rolls back. Fix the reported issue and restart the Panel to retry.

## SSH login protection

When upgrading from database version 022, the Panel applies migration 023 to create the policy and ban tables. New databases already include them. Later starts skip a completed migration. On failure, the transaction rolls back. Correct the reported issue and restart the Panel to retry. Existing SSH listener and authentication settings stay unchanged. Monitoring starts by default with PROXY Protocol disabled. Check the client IPs as described in [Login protection](ssh-gateway.md#login-protection) before enabling automatic bans.

## AI Workspace

Migrations 024 through 030 apply on upgrade from 023, including installations without a Sandbox. For nodes in use, back up the Connector state and volumes at the same point in time as the Panel. See [migration and recovery](ai-workspace.md#migration-and-recovery) before upgrading or rolling back.

Migration 026 moves all chat images and Workspace deliveries out of PostgreSQL at startup. Back up the database, volume and original `CREDENTIALS_MASTER_KEY` first. Allow enough disk space for every file plus encryption overhead. The Panel decrypts each file, re-encrypts it, syncs it to disk and verifies it by reading it back before dropping the old tables. Allow startup to finish. On failure, check the original key, directory permissions and free space, then restart. Rollback retains the old tables. Successful migrations do not run again.

The default directory is `/var/lib/opscairn/ai-library`. If overriding it with `AI_LIBRARY_DIR` or `ai_execution.library_dir`, use a dedicated persistent absolute path outside personal space and Sandbox mounts. Include it in the coordinated backup. PostgreSQL stores filenames, sizes, references and wrapped file keys. Restore matching database and file snapshots with the original master key.

## Back up

The Panel backup has four parts:

| Part | Contains |
| --- | --- |
| PostgreSQL database | Accounts, grants, assets, encrypted credentials, the audit log, monitoring history, memory, and the Panel CA shared by Agents and the Sandbox Connector, including its private key |
| `panel-data` volume | Encrypted AI library files, downloaded JDBC drivers, personal space files and accounts |
| `compose.yaml` and `config.yaml` | The deployment itself |
| `.env` | `CREDENTIALS_MASTER_KEY` and the database password |

Back up `.env` after each change. Store it separately from regular backups, for example in a password manager. Anyone who has both the database dump and the key can decrypt every stored credential.

This script stops the Panel briefly so that the database dump and the volume archive match. PostgreSQL keeps running.

```sh
#!/bin/sh
set -eu
umask 077
dir="backup-$(date -u +%Y%m%dT%H%M%SZ)"
mkdir "$dir"
cp compose.yaml config.yaml "$dir/"
docker compose stop controlplane
trap 'docker compose start controlplane' EXIT
docker compose exec -T postgres pg_dump -U opscairn -d opscairn -Fc > "$dir/opscairn.dump"
docker compose run --rm --no-deps -T --entrypoint tar controlplane \
  --acls --xattrs --numeric-owner -C /var/lib/opscairn -cpf - . > "$dir/panel-data.tar"
docker compose exec -T postgres pg_restore --list < "$dir/opscairn.dump" > /dev/null
echo "Backup written to $dir"
```

The dump contains the Panel CA's private key unencrypted, so keep backups as private as `.env`. Agents keep their own identity on each host ([where](agents.md#files-and-logs)); back that up too if you want to restore a host without enrolling it again.

## Restore

Restore into a new deployment directory, before the Panel has started there:

1. Copy `compose.yaml`, `config.yaml` and the original `.env` into the directory. Keep `OPSCAIRN_IMAGE` at the version that made the backup, or a newer one.
2. Start only PostgreSQL and load the dump:

   ```sh
   docker compose up -d --wait postgres
   docker compose exec -T postgres pg_restore -U opscairn -d opscairn --single-transaction < backup/opscairn.dump
   ```

3. Restore the volume:

   ```sh
   docker compose run --rm --no-deps -T --entrypoint tar controlplane \
     --acls --xattrs --numeric-owner -C /var/lib/opscairn -xpf - < backup/panel-data.tar
   ```

4. Run `docker compose up -d`, sign in with an existing account and check that the hosts come back online.

If the Panel starts before the restore, it creates an empty schema and `pg_restore` fails. In that case, run `docker compose down -v` in the new directory to remove its volumes, and start again from step 2.

Test restores regularly on a separate machine to confirm that the backups are usable.

## Upgrade

### Check the Panel version

Open **About OpsCairn** from the avatar menu to see the running version, latest stable release and latest pre-release. Select **Release notes** or a release tag to open the corresponding GitHub release in a new tab.

Only administrators see update indicators. On a stable build, a red dot appears on the avatar and menu item for a newer stable release. On a pre-release build, either a newer stable release or a newer pre-release can trigger the dots. A stable release supersedes earlier release candidates. Viewing the versions clears the dots and leaves the update labels visible. This browser remembers the tags seen by each account.

The Panel checks GitHub Releases anonymously at startup and roughly every six hours. It uses the network proxy configured for GitHub downloads or the environment proxy, skipping the GHProxy download prefix. If a check fails, the dialog shows unknown versions or marks cached results as stale. The Panel does not upgrade automatically.

### Upgrade to v0.5.0

Keep your existing Compose project, volumes, configuration and `CREDENTIALS_MASTER_KEY`. The v0.4.0 Compose template still works. AI Workspace is optional. The file library and background Shell tasks work without a Sandbox.

| Current version | Migrations at Panel startup | Existing Sandbox node |
| --- | --- | --- |
| v0.4.0 | 024–030 | AI Workspace was introduced after this release |
| v0.5.0-rc.1 | 026–030 | Protocol 2 requires an upgrade |
| v0.5.0-rc.2 | 027–030 | Protocol 4 requires an upgrade |
| v0.5.0-rc.3 | 029–030 | Protocol 4 requires an upgrade |
| v0.5.0-rc.4 | 030 | Protocol 5 remains compatible |

1. Let running tasks finish. [Back up the deployment](#back-up) and save a separate copy of `.env`. If you use a Sandbox, back up the [node state and workspace volumes](ai-workspace.md#migration-and-recovery) at the same point in time as the Panel.
2. When upgrading from v0.4.0 or rc.1, migration 026 moves chat images and Workspace attachments from PostgreSQL to the [encrypted file library](#ai-workspace). Check that its directory is persistent and has room for all files plus encryption overhead. Let the migration finish on first startup.
3. In the original deployment directory, edit `.env` and change only the tag in `OPSCAIRN_IMAGE` to `v0.5.0`. Run the following commands.

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

4. Check the logs for completed migrations and confirm that `/api/healthz` returns `ok`. Sign in and open an existing conversation to check its images and attachments. Migration 030 adds [conversation cache keys and cache lifetime](ai.md#diagnosing-prompt-cache-use). Existing models keep keys off and use the provider’s default lifetime.
5. If you use AI Workspace, check the Connector protocol under **Settings → AI Workspace**. For protocols below 5, [upgrade the original node separately](ai-workspace.md#upgrade-the-sandbox-node) and confirm it is online before running workspace tasks.
6. When upgrading from v0.4.0, update [Agents](agents.md#update) on managed hosts to enable [in-place text editing](hosts.md) in the host workspace.

If a migration fails, the Panel rolls back that step. Resolve the logged error and restart the Panel. Completed migrations are skipped. To roll back, stop the new Panel and [restore the pre-upgrade backup](#restore) with the matching image and master key. Restore the matching Sandbox node and volumes if applicable.

### Upgrade to v0.4.0

Use your existing Compose project, volumes, configuration and credentials master key. The only change to the v0.3.0 Compose template is a commented port mapping for the [optional SSH server](ssh-gateway.md#enable-the-server). Keep your current file unless you want to publish that port.

| Starting version | Migrations | SSH access after the upgrade |
| --- | --- | --- |
| v0.3.0 | 013–023 | The server and each account’s SSH access start disabled. Existing hosts and connections receive stable access numbers. |
| v0.4.0-rc.1 or v0.4.0-rc.2 | 019–023 | The Panel keeps your listener, authentication settings and account access. Login protection starts in monitor mode with PROXY Protocol off. |

Before scheduling the upgrade, check the size of the [audit log](#audit-log). Migration 022 locks and rewrites the table and builds an index. Allow extra time and free disk space. Review [automatic Agent updates](agents.md#update-controls) if you want to stage the rollout.

1. [Back up the deployment](#back-up), including a separate copy of `.env`. The backup script restarts the Panel on exit.
2. In `.env`, change only the tag in `OPSCAIRN_IMAGE` to `v0.4.0`. Run these commands from the original deployment directory.

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

3. Wait for the migrations to finish and check that `/api/healthz` returns `ok`. Sign in and verify your hosts, saved connections and audit history. Check the [Agent update status](agents.md#update) before using SSH commands, file transfers or forwarding through an Agent.
4. Review [authorized apps](mcp.md#manage-authorizations). Migration 020 removes the MCP web tools and their stored matching terms. It revokes web-only grants and preserves the other scopes on mixed grants. The built-in assistant retains web access. Reconnect clients that cache their tool list.
5. If you use the SSH gateway, check the reported client IPs before enabling [automatic bans](ssh-gateway.md#login-protection). For custom deployments, also review [`agent.listen`](configuration.md#settings). The plaintext listener now defaults to loopback. An explicit `:9090` still binds to all interfaces. Agent connections over mutual TLS on port 9091 are unchanged.

If a migration fails, the Panel rolls back that step. Fix the reported problem and restart the Panel to resume. To roll back the release, stop the new Panel and [restore the pre-upgrade backup](#restore) with the matching image and master key. An older Panel cannot open the upgraded database.

### From v0.2.0 to v0.3.0

Both releases use the same Compose template. Work in the original deployment directory and keep the volumes, `config.yaml`, database password and credentials master key.

1. [Back up the deployment](#back-up). The backup script restarts the Panel on exit.
2. In `.env`, change the tag in `OPSCAIRN_IMAGE` to `v0.3.0` and keep the same registry. Pull the image before stopping the old Panel.

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   docker compose logs --tail 100 controlplane
   ```

3. The Panel applies migrations 008 through 012 on first startup. Check the logs, confirm that `/api/healthz` returns `ok` and sign in to check your assets and monitoring history. Then check the [Agent update](agents.md#update) status.
4. MCP stays off by default. To connect external AI clients, have an administrator [enable the service](mcp.md#enable-access). Each user then authorizes their client in the browser.

If a migration fails, fix the problem reported in the logs and restart the Panel. To return to v0.2.0, [restore the pre-upgrade backup](#restore) with the old image. Never connect the old Panel to the upgraded database.

### From v0.1.1 to v0.2.0

When upgrading from v0.1.1 to v0.2.0, update the Panel first, then the Agents. Keep the same Compose project, volumes, `config.yaml`, database password and credentials master key.

If you use semantic search, the Panel queues active memories that were previously indexed only in part. Before upgrading, confirm that your embedding provider can receive the [full contents of those memories](ai.md#memory).

1. [Back up the deployment](#back-up). The backup script above restarts the Panel on exit.
2. Compare your configuration with the [v0.2.0 Compose template](https://github.com/naluoxi/opscairn/blob/v0.2.0/deploy/compose.yaml). Keep your custom ports and mounts and apply these changes.
   - In `postgres.healthcheck`, set `interval` to `60s` and `retries` to `3`.
   - Remove `platform: linux/amd64` from `controlplane` so Docker selects the host architecture.
   - Set `controlplane.depends_on.postgres.condition` to `service_started` and add `stop_grace_period: 45s` under `controlplane`.
3. Change the tag in `OPSCAIRN_IMAGE` in `.env` to `v0.2.0`. Check the configuration and pull the image before stopping the old Panel. The health check change recreates the PostgreSQL container using its existing volume.

   ```sh
   docker compose config --quiet
   docker compose pull controlplane
   docker compose stop controlplane
   docker compose up -d controlplane
   ```

4. The Panel applies database migrations on startup. Check `docker compose logs controlplane` and confirm that `/api/healthz` returns `ok`. Sign in and check your assets and monitoring history.
5. For each Agent that lacks remote update support, select **View update command** on the host’s **Agent** tab. Run the newly generated command on that host for the [first manual update](agents.md#manual-updates-and-migration).

There is no downgrade. To go back, restore the pre-upgrade backup with the previous image.

Migration 004 adds `ai_private_inputs` to databases at version 003. Fresh installations include this table. A failed migration rolls back its transaction. Correct the underlying problem and restart Panel with the original credential master key. Backups may contain encrypted temporary inputs and cannot reflect revocations made after the backup. To require fresh input after restoring a backup, clear this table while Panel is stopped.

## Troubleshooting

| Symptom | What to check |
| --- | --- |
| `/api/healthz` does not return `ok` | `docker compose ps` and the logs of both services. A common cause is a `DATABASE_PASSWORD` that changed after PostgreSQL was first initialized. |
| The installer downloads, but the host stays offline | From the host, check that it can reach `agent_endpoint` on port 9091 and that this address is in `agent.tls_sans`. Then read the [Agent log](agents.md#files-and-logs). |
| After recreating the containers, the Panel is empty and prints a new admin password | Compose ran under a different project name and created new volumes. Start it from the original directory, and look for the old volumes with `docker volume ls`. |
| Saved credentials cannot be decrypted | `CREDENTIALS_MASTER_KEY` is not the key that encrypted them. |
| Memory search only finds keyword matches | Check that the `vector` extension exists in the Panel's database and that a memory vector model is configured. |
| The admin password is lost | Another admin can reset it under **Users and grants** after verifying their own identity for this reset. If there is no other admin, create one and sign in with the password it prints: `docker compose exec controlplane controlplane user add -config /etc/opscairn/config.yaml -name rescue -role admin` |

These commands show the state and recent logs:

```sh
docker compose ps
docker compose logs --tail 100 controlplane
docker compose logs --tail 100 postgres
```

The log from the first start contains the initial admin password. Before sharing logs, remove the password and any addresses that should not be published.
