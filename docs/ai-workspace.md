# AI Workspace

[Documentation](README.md) · [简体中文](zh-CN/ai-workspace.md)

AI Workspace gives each [built-in assistant](ai.md) conversation a private working directory. You can use the Panel and the other AI tools without it. The Panel stores the configuration. One separate Linux node runs the Connector, OpenSandbox and the workloads. The Connector uses its own certificate to initiate a bidirectional gRPC connection to the Panel. It never registers as a managed host.

## File transfers

Import files referenced in the current chat or authorized personal space files into `/workspace`. Deliver regular files to the library or save them under a new personal space path. The library and personal space have independent quotas. Imports can replace regular files in the Workspace. Exports to personal space require an unused destination. Transfers follow the conversation’s approval mode. Importing files that originated on a managed host requires confirmation.

The default limit is 1 GiB per file in both directions. Administrators can lower the library file size limit. Text tools retain their 2 MiB limit. Keep the source stable during the transfer and leave enough free Workspace storage to stage the incoming file. The library also works without a Sandbox.

## Install on a dedicated Linux host or VM

1. Use amd64 or arm64 Linux with systemd 250 or later, `systemd-creds`, Python 3.9+, Bash, curl, tar, coreutils, util-linux, e2fsprogs, loop devices and a kernel supporting nftables. Allow at least 2.5 GiB RAM and 8 GiB free in `/var/lib`. Add room for each reserved disk, Docker layers, logs and the OS. Use a dedicated rootful Docker Engine 28+ with its local Unix socket, standard bridge networking and no user-namespace remapping. A container shares the execution node's kernel. Keep that node separate from production hosts.
2. As an administrator, select **Register Sandbox node** in **Settings → AI Workspace**. Check the gRPC address. It defaults to the advertised Agent endpoint, or the Panel hostname in your browser and the mTLS listener port (9091 by default). For a reverse proxy or port mapping, enter the address reachable from the node, such as `agent.example.com:19091`. The node also needs outbound HTTPS to the Panel with a trusted certificate. HTTP is permitted only for loopback testing. The node needs no new inbound port.
3. Copy the command and run it as root in an interactive terminal on the node. Copy the token separately and paste it at the prompt. The `--prompt-token` option hides input. For automation, omit that flag and pass the token in the installer's `OPSCAIRN_SANDBOX_TOKEN` environment variable. Existing Docker installations are checked and left at their current version. When Docker is absent, run the saved installer in a terminal to confirm installing Docker CE on Debian or Ubuntu. Noninteractive installation requires `--install-docker`.
4. Wait for the settings page to show the node online with its version and protocol. Set capacity before the first tool call. Tokens expire after 15 minutes. If the installer wrote the configuration but enrollment was interrupted or timed out, select **Re-register an existing node** and run `sudo bash install-sandbox.sh --upgrade --prompt-token` on the same node with a fresh token. Keep the original `--dir` for local packages. Leave the gRPC address blank to keep it or supply a corrected address. Registration uses the saved Panel URL. Check `panel` in `/etc/opscairn-sandbox/config.json` if it fails.

The matching Release installer checks the SHA-256 of the Linux package. It builds the [Debian image](../deploy/sandbox/Dockerfile) locally with Git, Python, venv, curl, jq, ripgrep and text tools. Before building, the installer checks for `debian:trixie-slim` and the OpenSandbox 1.3.1 images locally. It fetches missing images with `docker pull` using the Docker daemon’s proxy settings. The local-only tag uses `127.0.0.1:1` to prevent a missing cache entry from falling back to a public registry. Re-run the installer with `--upgrade` if the image is pruned.

To use a Debian mirror for the managed Workspace image, append `--apt-mirror https://mirrors.ustc.edu.cn` to the install or upgrade command. Supply an HTTP or HTTPS base URL without credentials, query or fragment. The installer appends `/debian` and `/debian-security`. Fresh installs default to Debian’s official repositories. Upgrades reuse the selection in `/etc/opscairn-sandbox/deployment.json` unless overridden.

HTTPS builds temporarily mount the node’s `/etc/ssl/certs/ca-certificates.crt` through BuildKit. HTTP retains Debian signature verification but lacks transport encryption. This option only affects APT inside the image build. Configure host APT and Docker registry access separately. If Docker client proxy settings inject `HTTP_PROXY` into containers, include `localhost,127.0.0.1,::1` in `noProxy` so OpenSandbox can reach its local health endpoints. Existing OpenSandbox services use their own image and reject this option.

For a development build, run `make sandbox-assets`, copy `dist/sandbox` to the node and use the generated script with `--dir ./dist/sandbox`. For example, in a root shell with the token already set:

```bash
bash ./dist/sandbox/install-sandbox.sh --dir ./dist/sandbox \
  --panel https://panel.example --grpc panel.example:9091
```

## Trust and isolation

The [Server, execd, egress and Go SDK](https://github.com/opensandbox-group/OpenSandbox/releases/tag/release-1.3.1) are pinned to 1.3.1. The Server listens on `127.0.0.1:18580` and publishes sandbox endpoints on loopback. The Server requires the Docker socket. Treat its API key as a privileged credential. Keep the API, Docker socket and node accounts private. The non-root Connector has no Docker group membership. A separate systemd socket activates a privileged helper that manages only its recorded volumes. The Workspace receives its private volume, with commands running as UID/GID 1000. No host home directory, Docker socket, cluster credentials, Panel identity or model key is mounted in the workload.

### OpenSandbox credentials

The installer encrypts the API key with the node's host key using `systemd-creds`. At startup systemd supplies the key to the Connector in its private credentials directory. The managed Server's TOML is encrypted separately. Only while that service runs, a root-only copy at `/run/opscairn-opensandbox/server.toml` is mounted read-only into the Server. Administrators retain responsibility for the original `--api-key-file` on external installations.

`--upgrade` migrates the old inline `runtime.api_key` and preserves the key and environment presets. After the managed Server passes its health check the installer removes the old plaintext `/etc/opscairn-sandbox/server.toml`. Protect or remove plaintext copies in older backups. This protects against disclosure of the configuration files alone. Root on the node can decrypt the credentials.

Back up the original node's `/var/lib/systemd/credential.secret` separately and securely. Preserve the original machine identity for recovery. Other services may share this host key. Never overwrite another machine's host key. For migration, use systemd's credential tools to re-encrypt the credentials for the destination before retiring the source.

### Network administration

The Connector asks OpenSandbox for a [dns+nft policy](https://github.com/opensandbox-group/OpenSandbox/blob/release-1.3.1/docs/guides/network-security.md) in each Workspace network namespace. By default it denies new connections to the entire Workspace allocation pool, local node addresses, addresses resolved for the Panel, gRPC and OpenSandbox endpoints, additional protected ranges, link-local destinations, multicast and limited broadcast. The remaining destinations follow the administrator's network rules. There is no blanket block on private or public networks. By default this blocks all application ports on protected addresses.

- **Docker** requires the standard dedicated bridge on this host. OpenSandbox 1.3.1 rejects custom Docker networks with an egress policy. The volume helper reads the actual default bridge subnets when mounting the disk. Only these subnets are used for peer isolation. Do not attach unrelated services to this bridge. To protect extra management addresses on an existing node, add a string array such as `"control_cidrs": ["192.0.2.10/32"]` to the `runtime` object and restart the Connector after tasks finish.
- **Kubernetes** requires explicit Pod pools and control addresses. Reserve an address pool for these workloads if other Pods must remain reachable by IP. Use a CNI that enforces NetworkPolicy and restrict ingress to authorized management components. Do not expose Workspaces via Services, external IPs, ingress routes or forwarding. The Connector cannot discover translations or other clusters' addresses.
- **On either backend**, include any other ways to reach the node, the Panel or the runtime in `--control-cidrs`. Include every frontend and backend address for NAT, virtual IPs, multiple DNS answers and alternate interfaces. Block any remaining routes in the surrounding network. The Connector checks the effective mode and requested rules before execution and lease renewal. It refuses a missing pool, unresolved endpoint or policy mismatch. Drain tasks and recreate runtimes before changing networks or addresses. Existing connections are not retroactively filtered. Do not enable the node if these controls cannot be enforced.
- OpenSandbox 1.3.1 reserves DNS proxy traffic, blocks TCP/UDP 853, and permits local loopback, established replies and protocol infrastructure traffic. The Workspace shares loopback with its own execd and egress endpoints. Protected operations require separate credentials. Keep the workload unprivileged without `NET_ADMIN` or `NET_RAW`. Administrators are responsible for proxy forwarding, including access to management addresses through a proxy. Test permitted and blocked destinations, peer isolation and control endpoints with your own fixtures.
- The installer does not modify the host firewall, CNI or cluster network policies. Installing or starting Docker can cause Docker itself to create bridges, forwarding and NAT rules.

### Network access and outbound exceptions

Administrators set one policy for all Workspaces on the node in **Settings → AI Workspace → Network access**. Docker and Kubernetes use the same rules.

| Mode | Outbound access |
| --- | --- |
| Allow by default | Direct internet and LAN access within the boundaries above, including DNS. Exceptions can open selected ports on protected addresses. |
| Exceptions only | Only the listed IPs, protocols and ports. DNS is disabled. Specify proxies by IP. |
| Offline | No external connections or DNS. Remove all exceptions first. Local loopback, protocol infrastructure traffic and replies to management requests remain available. |

Each of the 64 exceptions can specify one IPv4 or IPv6 unicast address, TCP or UDP, ascending non-overlapping ports or ranges such as `7890,8000-8010`, and an optional note of up to 256 bytes. Hostnames, subnets, loopback, link-local addresses and reserved ports 53 and 853 are unavailable. Host, CNI and perimeter rules still apply.

For a proxy sharing the control plane address `192.0.2.5`, choose **Allow by default** and add just `192.0.2.5`, TCP, `7890`. Applications can still connect directly to the internet. Direct access to port 9091 on that address remains blocked. Set `HTTPS_PROXY=http://192.0.2.5:7890` for applications that use a proxy. Exceptions do not route traffic automatically.

**Risk** An exception exposes the selected service to every Workspace. The filter sees the proxy address only. A proxy could forward requests to otherwise protected services. Restrict destinations and ports at the proxy and avoid exposing management interfaces.

After saving, wait for acknowledgement. Active tasks can finish with the old rules. Idle containers are retired and the next run mounts the original volume with the new settings. For immediate restrictions, stop tasks and verify that old containers have exited. The Connector checks the custom sidecar policy receipt and refuses execution on mismatch.

## Workspace environment variables

Add, change or remove variables in **Settings → AI Workspace → Environment variables**. They follow the same rollout as network settings. Values are stored in plaintext in the Panel database and node state and are visible to every Workspace. Keep secrets out. Panel values override local presets by name. Removing an override restores the local preset. The following steps are optional for node-local presets.

On the Connector host, use `sudoedit /etc/opscairn-sandbox/config.json`. Add the following `env` member **inside the existing `runtime` object**. Keep the endpoint and image settings. Keep the file owned by `root:opscairn-sandbox` with mode `0640`.

```json
{
  "env": {
    "HTTPS_PROXY": "http://proxy.example:3128",
    "HTTP_PROXY": "http://proxy.example:3128",
    "NO_PROXY": "localhost,127.0.0.1"
  }
}
```

After jobs finish, run `sudo systemctl restart opscairn-sandbox`. The Connector sends these literal strings to OpenSandbox when it creates each Docker container or Kubernetes Pod, including when reattaching a volume. The installer preserves the map on upgrade. This does not change egress rules or grant access to a proxy.

All programs in all Workspaces on this node can read and print these values. Never include credentials or authenticated proxy URLs. The Connector does not copy its process environment into the workload. Remove `env` to clear the presets.

Use up to 64 string entries. Names match `[A-Za-z_][A-Za-z0-9_]{0,63}`. Values allow 4,096 bytes each, excluding NUL. The combined size of names and values is limited to 16 KiB. Runtime settings including `HOME`, `TMPDIR`, `PATH`, loader and shell startup variables, and the `EXECD_`, `OPENSANDBOX_`, `OPSCAIRN_`, `LD_` and `JUPYTER_` prefixes are reserved. Invalid presets prevent startup.

## Existing OpenSandbox installation

External installations must build the OpsCairn Egress sidecar. From the matching Sandbox archive for the worker architecture, copy only `Dockerfile.egress` and `opscairn-egress` into an empty directory. Run `docker build -f Dockerfile.egress -t registry.example/opscairn-egress:v1 .`, distribute the image to every worker, and set OpenSandbox `[egress].image` to this image with `mode = "dns+nft"`. Replace the example tag. Managed Docker builds this image locally during installation.

Pass `--endpoint https://sandbox.example --api-key-file /root/server.key --image registry.example/workspace:v1`. The installer checks the service version and authenticated API and skips the managed Server and image build. On Docker, run it on the daemon host and use the same bridge, loopback, execd authentication and egress settings. Use a root-owned key file with mode 0600.

Build the image from the release Dockerfile. If you customize it, check that UID 1000 cannot write to the image layer, including `/tmp`, `/var/tmp` and `/run/lock`. Those writes bypass the volume quota. Commands use `/workspace/.tmp` for temporary files.

### Connect an existing Kubernetes or K3s cluster

On Kubernetes 1.36+ with BatchSandbox, enable the [native sidecar](https://kubernetes.io/docs/concepts/workloads/pods/sidecar-containers/) startup check before creating Workspaces. As a cluster administrator apply the packaged [admission policies](../deploy/sandbox/egress-kubernetes.yaml) and label the dedicated namespace. Replace the example name. Never label shared or system namespaces.

```sh
kubectl apply -f egress-kubernetes.yaml
kubectl label namespace workspaces opscairn.io/workspace-egress=enabled
```

The policy moves OpenSandbox’s `egress` container into the init sequence and waits for a successful startup probe before launching the workload. Verify that Pods without the sidecar are rejected and that invalid rules keep the workload waiting. A readiness probe alone cannot guarantee this ordering. Use managed Docker if these admission controls are unavailable.

Deploy OpenSandbox 1.3.1 and its workload controller first. The Linux installer sets up only the Connector and the volume helper. Install the cluster, Helm charts and storage driver separately. This mode does not require Docker on the Connector host. Run the Release installer in a root shell with the registration token set.

```bash
bash ./install-sandbox.sh \
  --panel https://panel.example --grpc panel.example:9091 \
  --endpoint https://sandbox.example --api-key-file /root/server.key \
  --image registry.example/workspace:v1 \
  --kubeconfig /root/pvc.yaml --namespace workspace --storage-class isolated \
  --workspace-cidrs 10.42.0.0/24 \
  --control-cidrs 10.43.0.1/32,192.0.2.10/32
```

Replace the example ranges with your own. `--workspace-cidrs` must cover every IPv4 and IPv6 Pod pool where a Workspace may run. Include the Kubernetes API Service IP, all node management addresses, control gateways and reachable aliases in `--control-cidrs`. Both options take canonical, comma-separated CIDRs, up to 128 in total. Use /32 or /128 for a single address. Before upgrading older nodes, set `workspace_cidrs` and `control_cidrs` as arrays of strings in the `runtime` object of `config.json`.

- Install `kubectl`. Give the volume helper a self-contained kubeconfig with only `get`, `create` and `delete` on PVCs in a dedicated namespace. Configure OpenSandbox to create on-demand Pods in the same namespace.
- Use separate upstream RBAC for the OpenSandbox Server. With egress enforcement the Server needs to create a signing Secret in the dedicated namespace. Keep this permission away from the volume helper and workloads. Version 1.3.1 lists `sandboxes` in the `sandbox.fast.io` group even with BatchSandbox. Missing `list` permission can cause `/v1/sandboxes` to return 503.
- Build a trusted image from the matching Dockerfile. Each worker must be able to pull it or have the specified version preloaded. For preloaded images set the upstream `[kubernetes].image_pull_policy` to `"IfNotPresent"`. The installer never publishes or updates external images.
- Configure `[execd].auth_signing_key_file`. Use a secure gateway or allow direct Connector access to the Pod's execution and egress policy endpoints on an isolated network. Block other workloads from those endpoints. Keep `dns+nft` enforcement and restrict both ingress and egress with cluster network policies. Disable privileged mode, `NET_ADMIN` and `NET_RAW` for the workload. Disable host networking, host mounts and automatic service account token mounts. In 1.3.1, `[egress].disable_ipv6 = true` enables a privileged init container. Set it to `false` to avoid this privilege and verify live IPv4 and IPv6 deny rules. Allow additional CPU and memory for the egress sidecar.
- Grant UID/GID 1000 write access to the data volume. Prefer volume root permissions set by the storage provider. If using `fsGroup`, verify that it does not make the shared volume containing execd writable by the Workspace user.
- Each conversation gets a randomly named PVC. Use storage that enforces the requested size, reclaims volumes with `Delete` and clears old contents before reuse. Restrict other workloads from attaching the claims. `ReadWriteOnce` allows multiple Pods on the same node. A PVC request alone cannot bound writes to an ordinary host directory, including the default K3s local-path storage. Verify capacity and usage at the storage provider. Node disk metrics describe the helper's local filesystem.

## Manage workspaces

From **Settings → AI Workspace → Manage workspaces**, administrators can search by user or conversation ID and filter by status and minimum idle days. Other users’ conversations show only an ID, account and resource information. Only the conversation owner can open the chat, list files, preview or download them. Owners can also open their workspace from the chat toolbar.

- **Browse files** lists 100 entries per page. Preview up to 65,536 characters of a regular UTF-8 file up to 2 MiB. Downloads support regular files up to 1 GiB and exclude symlinks, hard links and special files. Listing workspaces never starts a container. Browsing files updates the last use time and prompts before restarting a stopped container.
- **Pin** excludes the volume from age-based and bulk deletion. It still counts against the budget and the container can still be released. Wait for node confirmation. Unpinning restarts the idle clock. Keep backups in case of node revocation or storage failure.
- **More → Release container** stops an idle container and retains the volume. **Delete volume** permanently removes its data and keeps the chat and exported files. The next Workspace tool call creates a new volume. Deleting a pinned volume or its conversation requires a second confirmation.
- Select rows or all filtered results to pin, release containers or delete volumes in bulk. Release and deletion skip active tasks. Bulk deletion also skips pins. Review the count and estimated reclaimed space. The browser submits each action separately. Leaving the page stops remaining submissions. Refresh after conflicts, timeouts or disconnects before retrying.

On Kubernetes, the Connector waits for the Pod to terminate before deleting the PVC. If the workspace still shows **Deleting**, cleanup continues in the background and resumes after a Connector restart. Refresh the list to check progress without resubmitting the request. The storage driver determines when the space becomes available.

### Docker disk allocation

Choose preallocation (default) or sparse files in **Settings → AI Workspace**. Changes apply to new volumes. Existing volumes retain their size and mode. Older images are treated as preallocated. Both modes count their full logical size against the budget. The manager estimates disk usage from allocated image blocks, including filesystem metadata. Kubernetes uses the PVC storage class. Check usage with the storage provider.

Sparse files grow on demand. These volumes mount with ext4 `discard` so supported loop devices and host filesystems can reclaim blocks when files are removed. Reclamation can be delayed, especially for files still open. Below 512 MiB of free space the node refuses new sparse volumes and blocks new AI tasks on sparse volumes based on its latest sample. Running jobs can still exhaust the disk. Leave headroom and monitor free space.

## Limits and recovery

The first Workspace tool call starts a sandbox. Defaults are one CPU, 2 GiB RAM, a 5 GiB volume, 30 minutes per task, four simultaneous tasks and 50 GiB of reserved volumes per node. New allocations can be refused earlier if the node lacks capacity. Docker reserves a separate fixed-size ext4 filesystem for each named volume. Filesystem metadata consumes some space. Existing disks retain their original sizes.

Idle time begins after the last foreground or background task finishes. After 15 minutes by default the container is deleted. Files and virtual environments under `/workspace` return on the next call. Deleting a conversation also schedules deletion of its volume. Set a retention period in days for automatic removal of inactive data. Zero disables that policy. Export important files to personal space before deletion.

When slots, CPU or memory run low, the node releases the least recently used idle containers first. It keeps volumes and active tasks. After a failed first start it reclaims a newly created volume only after confirming ownership, shutdown and that no task was dispatched.

Settings saved offline stay pending. Expand the message to see the last values confirmed by the node. If another administrator changed the settings, review your draft before reloading it. A running node continues local maintenance with the last applied settings while disconnected. After a restart the Connector waits for the first successful configuration sync before expiring volumes by age. Idle container cleanup and previously recorded deletions continue. Short server leases bound the lifetime of abandoned runtimes. Reconnect the original node to finish pending deletions. Preserve the following directories together when backing up a quiescent node.

| Path | Contents |
| --- | --- |
| `/etc/opscairn-sandbox` | Private configuration, encrypted OpenSandbox credentials and optional PVC credentials |
| `/var/lib/opscairn-sandbox` | Connector identity and conversation leases |
| `/var/lib/opscairn-sandbox-volumes` | Volume ownership journal and Docker disk images |
| `/var/lib/opscairn-opensandbox` | Local lifecycle Server state |

Use `journalctl -u opscairn-sandbox` and `journalctl -u opscairn-opensandbox` to investigate connection or startup failures. Check `systemctl status opscairn-sandbox-volume.socket` for volume errors. Resolve ownership or storage mismatches before retrying. Never prune volumes or remove records by name prefix.

## Upgrade the Sandbox node

v0.5.0 requires Connector protocol 5. Updating the Panel leaves the node unchanged. Nodes running rc.4 are compatible. Upgrade rc.1 through rc.3 nodes separately. After [backing up](#migration-and-recovery) and upgrading the Panel, run this command on the original Sandbox node.

```sh
curl --disable -fsSL --proto '=https' \
  'https://github.com/naluoxi/opscairn/releases/download/v0.5.0/install-sandbox.sh' | \
  sudo bash -s -- --upgrade
```

The installer verifies the package, preserves the node identity, settings and workspace volumes, and restarts services. With the built-in Docker backend it rebuilds images on the node, so make sure the builder can fetch base images and APT dependencies. For an [external OpenSandbox installation](#existing-opensandbox-installation), update the matching Egress image and configuration separately. Confirm the node is online with protocol 5 under **Settings → AI Workspace**.

Online nodes renew certificates automatically. Administrators can track the Connector’s CA rotation progress under [Settings → Certificate management](agents.md#ca-rotation).

## Revoke a Sandbox

When retiring a node, an administrator can select **Revoke Sandbox** under **Settings → AI Workspace** and confirm. This works online or offline. The Panel disconnects the Connector, invalidates its certificates and unused registration token, removes its key binding and records the action in the audit log. The node leaves CA rotation.

Chats and exported attachments remain available. The Panel forgets all prior workspace mappings and pending volume deletions. Register a replacement with a fresh token. Each existing chat starts with an empty volume on its first workspace call. Export important files before revoking the node. This action cannot be undone.

Revocation leaves the old host's services and disks in place. Its last applied retention policy can still expire idle volumes. Stop the retired Connector separately and verify backups and volume ownership before cleaning up its storage.

## Migration and recovery

From 028, [migration 029](../controlplane/migrations/029_workspace_pin.sql) adds a deletion confirmation guard to conversation volumes. Existing workspaces start unpinned. The node persists the pin itself. After a lost pin acknowledgement, deleting the conversation can still require confirmation. A failed migration rolls back. Fix the cause and restart to resume without rerunning completed migrations. To roll back, restore a matching pre-upgrade set of Panel, Connector, database and volume backups.

Upgrading from schema 023 runs [migration 024](../controlplane/migrations/024_ai_workspace.sql) and [migration 025](../controlplane/migrations/025_workspace_node.sql), even without a Sandbox. Migration 024 adds registration, volume mappings, pending cleanup and encrypted exports, and allows Workspace execution sessions. Migration 025 records configuration revisions, node acknowledgements and certificate rotation progress. It preserves existing settings and identity. [Migration 026](../controlplane/migrations/026_ai_library.sql) transfers all historical chat images and delivered attachments to the encrypted file library and verifies each file before dropping the old tables. Installations on 025 start at 026. New databases use the latest schema. Before upgrading, verify that the Panel has access to the original `CREDENTIALS_MASTER_KEY` and that the library directory (default `/var/lib/opscairn/ai-library`) is writable, has enough free space and is included in backups. A failed migration rolls back its own transaction. Fix the cause and restart the Panel to resume without repeating completed migrations.

Before upgrading, drain tasks and let idle runtimes expire. Stop the Panel and Connector and quiesce the local Server or external storage. Make a [Panel backup](operations.md#back-up) and a matching snapshot of the directories above and any external volumes at the **same point in time**. Preserve permissions, ownership, volume labels and encryption keys. Back up Docker disk images with the filesystems unmounted. A Panel backup alone cannot reconstruct Workspace files.

Restore the database, Panel files and secrets, Connector state, volume journal and underlying storage together before starting either side. Check Kubernetes claim UIDs and Docker ownership labels against the journal. A fresh PVC with the same name has a different identity. If ownership does not match, keep the Connector stopped and recover the original storage records. Start the lifecycle service, Panel and Connector and check the node status before accepting new tasks. To roll back to a pre-026 Panel, stop the Connector and restore the **pre-migration backup** with the matching Panel version.
