# Agents

[Docs](README.md) · [简体中文](zh-CN/agents.md)

An Agent is a small service that runs on each managed host. It connects out to the Panel on port 9091 over mutual TLS, reports metrics every 3 seconds, and carries terminal sessions, file transfers, Docker actions and approved AI commands. Hosts can also be managed over SSH without an Agent; see [Hosts and remote access](hosts.md).

When both the Agent and Panel support zstd, the Agent tries to compress metric reports and SMART snapshots of 1 KiB or more. It sends the compressed data only if the payload shrinks by at least 10%. This requires no configuration and preserves the sampling interval and all network interface details.

## Platforms

| OS | Architectures | Installed as |
| --- | --- | --- |
| Linux | amd64, arm64, armv7 | A root service under systemd, OpenRC, SysVinit, BusyBox init or OpenWrt procd |
| macOS | amd64, arm64 | A LaunchAgent for the signed-in user, or a LaunchDaemon when installed with `sudo` |
| Windows | amd64, arm64 | The `OpsCairnAgent` service, running as LocalService |

Stable and RC builds use the [GitHub Release](https://github.com/naluoxi/opscairn/releases) matching the Panel tag. For installation, replacement, reinstallation and manual updates, the host downloads both the script and its platform package from that release. The script verifies the package SHA-256 before installation. The Panel still provides the public CA and enrollment service. Generate a fresh command after upgrading the Panel. Old Panel package URLs have been removed.

## Install

Open the host under **Assets**, go to its **Agent** tab, choose the operating system and generate a command. The command contains a one-time enrollment token that stays valid for 24 hours. **Allow remote updates** is selected by default on all three platforms. Clear it before generating the command if you want to update only on the host.

Expand the download proxy options to set a network proxy and an HTTPS GHProxy prefix. Both settings apply to the GitHub script and package downloads for this command only. They are never saved to the Agent. Linux and macOS support separate HTTP and HTTPS proxies. GitHub uses HTTPS. Omit credentials from proxy URLs. Use only a trusted GHProxy operator, who could modify the script and read the token.

Development builds have no release tag. The Panel serves the script. Copy the matching package from the same build’s `dist/agent-assets` to the managed host and set `OPSCAIRN_AGENT_DIR` to its absolute directory in the installer process. On Linux, replace `sudo sh` on the right side of the pipe with `sudo OPSCAIRN_AGENT_DIR=/opt/packages sh`. On Windows set `$env:OPSCAIRN_AGENT_DIR` before running the command.

- **Linux:** the download command requires `curl` and `sh`. Omit `sudo` if already running as root. Installation and manual updates check the available tools and BusyBox options, then use the existing APT, DNF, YUM, Zypper, Pacman, APK or opkg to install missing dependencies such as Bash, tar and flock. If a required tool remains unavailable, setup stops before enrollment or stopping the existing service.
- **macOS:** run it in Terminal. As a normal user it installs a LaunchAgent, which needs a logged-in desktop session. Using `sudo /bin/bash` on the right side of the pipe installs a LaunchDaemon that runs as the hidden `_opscairn_agent` account.
- **Windows:** run it in an elevated Windows PowerShell 5.1 window on 64-bit Windows.

On Linux and macOS, installation and manual updates try to install or upgrade `smartmontools` to 7.3 or later. On macOS this requires an existing Homebrew installation and a non-root account. On DSM the installer uses an existing Entware installation and leaves the built-in `smartctl` intact. The Linux Agent prefers a system version with standby protection and also checks `/opt/sbin/smartctl` and `/opt/bin/smartctl` when needed. No changes to PATH or the service definition are required.

If SMART tools are unavailable, installation continues with limited disk health data. The host’s **Collect disk health** setting controls sampling. The Agent does not require `smartd`, but some distributions, including Debian, enable that service when installing the package. Uninstalling the Agent leaves packages in place.

The host shows as online within a few seconds.

## Files and logs

| Install | Program and identity | Log |
| --- | --- | --- |
| Linux | Program in `/usr/local/lib/opscairn-agent/`, identity in `/var/lib/opscairn-agent/` (`/etc/opscairn-agent/` on OpenWrt) | `journalctl -u opscairn-agent` under systemd, `logread` on OpenWrt, otherwise `agent.log` in the identity folder |
| macOS LaunchAgent | `~/Library/Application Support/OpsCairn Agent/`, identity in its `state/` folder | `agent.log` in the same folder |
| macOS LaunchDaemon | `/Library/Application Support/OpsCairn Agent/`, identity in its `state/` folder | `agent.log` in the same folder |
| Windows | `%ProgramFiles%\OpsCairnAgent\`, program in `bin\` and identity in `state\` | No log file yet |

The identity folder holds the Agent's certificate and private key. Keep it when you update or reinstall the Agent. If it is lost, the host has to enroll again as a new Agent.

## Reverse TCP listeners

The Panel and Agent negotiate `tcp-listen-v1` on the authenticated control connection. This also requires `tcp-forward-v1` and `tcp-forward-half-close-v1`. Upgrade the Panel first, then the Agent. Older Agents can continue using their existing tunnels. A missing capability or failed bind never redirects a listener to the Panel or another connection.

Each listener binds one authorized IPv4 or IPv6 address and a fixed port from 1 to 65535 on the managed host. An explicit wildcard binds only its address family. The Agent verifies a one-time ticket with the Panel before binding. Each accepted TCP socket uses a separate ticket and data stream. Listeners count toward the Agent's shared 16-channel limit, with up to four listeners per Agent. Automatic updates wait for listeners to close.

The Agent requests renewal every five seconds. It closes the listener and all its sockets if the control connection ends or either the control or listener stream goes without confirmation for 15 seconds. Cancellation, a forced update or replacement of the Agent connection also tears them down. A successful close confirms the Agent has released the port. After a network failure, allow the lease to expire before retrying. Reconnecting does not restore previous listeners.

## Update

The Panel uses the Agent version pinned in its build manifest, including release candidates. You can skip intermediate versions. As an administrator, edit the host under **Assets** and open **Agent** to see the reported version, target and progress. Refreshing the page restores the current task.

### Remote updates

Standard Linux, macOS and Windows installations can update to a newer version for the same operating system and architecture. The Agent downloads and verifies the package over its existing mutual TLS connection. No additional inbound port is needed. The managed host needs no GitHub access.

The Panel downloads each required archive from GitHub on demand, checks its size and SHA-256 against the embedded manifest and caches it on persistent storage. Concurrent requests for the same package share a download. The host remains usable during preparation. Automatic tasks retry after a download or verification failure. If an immediate update expires or is cancelled, confirm it again to retry.

Administrators can set an HTTPS GHProxy prefix and an HTTP or SOCKS5 proxy under **Settings → GitHub downloads**. Leaving the proxy unconfigured uses the Panel’s environment. Hosts do not receive these settings. For offline remote updates, place the original release archives under `/var/lib/opscairn/cache/agents/<tag>/` inside the Panel container. Keep the original filenames. The Panel verifies cached archives before sending them over mutual TLS.

Select **Test connection** to read the header of a Linux package for the current release using the settings in the form. This leaves the saved settings and cache unchanged. The Panel verifies the complete package when it downloads it.

**Agent package cache** shows the count and total size of verified packages for the current release. Expand **Cache details** to see each platform’s package size, status and any failure reason. Save any changes to the download settings, then select **Cache all** to fetch missing or damaged packages. Downloads continue after you leave the page. **Clear cache** asks for confirmation and removes only current-version packages, keeping active downloads and packages needed by unfinished updates. Before clearing an offline cache, make sure you can restore its contents.

The Panel checks the cache daily and removes older release archives more than 30 days old. It keeps the current release and any version referenced by an unfinished task or a task completed in the last 30 days.

Allowing remote updates means trusting the Panel to supply executable code. Protect the Panel and its image source. The new version runs under the existing service account.

- On Linux the service runs as root.
- On macOS the LaunchAgent runs as the logged-in user and the LaunchDaemon runs as `_opscairn_agent`. The installed launcher starts the confirmed version in `state/active-agent` after a remote update.
- On Windows the service runs as LocalService. The installer grants its service SID permission to update the program in `bin\` and start the OpsCairnAgent service.

### Update controls

- **Automatic updates** are enabled by default for each host. The Panel queues an update for 15 minutes after discovery, then waits for tasks and connections such as terminals, file transfers, tunnels and database sessions to finish. Turning this off cancels queued automatic updates. Administrators can still update immediately.
- **Update now** can start a queued automatic update early. Once confirmed, it proceeds without waiting and **may interrupt active tasks and connections**. While the update runs, the Agent rejects new tasks and connections. Try again when the update finishes.
- **The host setting takes precedence.** Clearing **Allow remote updates** adds `--disable-remote-update` to the installer command (`-DisableRemoteUpdate` on Windows). This blocks both automatic and immediate updates. The Panel still shows the host preference but cannot override the local setting. The current installers preserve the restriction across manual reinstalls and downgrades.

To allow remote updates again, edit the manual update or reinstall command on the host. On Linux and macOS, add `--enable-remote-update` at the end of the release command. On Windows append `-EnableRemoteUpdate` to the PowerShell command. Remove any disable option first.

### Manual updates and migration

Agents without remote update support need one manual update first. Check the target version and **Allow future remote updates**, choose **View update command**, then run the command on the host. On macOS use the original login account for a LaunchAgent or an administrator shell for a LaunchDaemon. On Windows run PowerShell as administrator. The installer migrates recognized standard service definitions and preserves the identity and endpoint. Maintain custom services through their original deployment procedure. The installer preserves systemd overrides, which prevent remote updates.

If a Linux Agent does not report its installation method, the Panel only offers a manual upgrade to a newer version. All five service managers use the same `--server` and `--update-agent` arguments. The installer detects the architecture, version and service manager locally. It checks the service template, permissions, process and arguments, identity and certificates. Changes to the running process or definition during download abort the update. Forced reinstalls and downgrades still require the expected source version and architecture.

For a standard installation, the tab also offers a reinstall command when the versions match, or a downgrade command showing both versions when the target Agent is older. These commands include `--force` (`-Force` on Windows) and preserve the Agent's identity. Development builds do not offer these commands.

When downgrading Linux to a version that lacks the remote update flag, use an installer that supports service template migration. Older installers cannot migrate the new template.

### Failed updates or missing results

- If package verification fails or several hosts fail in succession, the Panel pauses automatic updates for that package. Check the package and recent failures before trying again. **View update command** remains available while an automatic update is queued or paused.
- The Panel must confirm the new version during a trial run. If the trial fails, the Agent attempts to return to the previous version. Check the cause before retrying manually. Automatic rollback is not guaranteed after replacement. Rolling back the Panel does not downgrade the Agent.
- If you see **Update outcome unknown**, check the service, running version and logs on the host and allow time for reconnection. Select **Mark unsuccessful** only after confirming the update failed and will not resume. This closes the task on the Panel and cannot undo actions already sent. If the service will not start, preserve the identity folder and any program backups, such as `.opscairn-agent.previous` on Linux, `state/.opscairn-agent.previous` on macOS and `bin\previous.exe` on Windows. Verify the backup version and service arguments before restoring locally.
- If a **manual Linux update** fails, the installer tries to restore the previous program and service definition together. If interrupted and prompted to recover, use the same verified installer and run `sudo sh install.sh --recover-service-update` with that option alone. This command only recovers interrupted manual updates.

## Retire or replace an Agent

**Retire Agent** on the **Agent** tab revokes the Agent's certificate and disconnects it. Nothing is removed from the host. To move the asset to a new machine, or to reinstall after the identity folder was lost, retire the old Agent first. The tab then offers a replacement command that enrolls the new Agent under the same asset.

Retirement keeps stored monitoring data by default. To remove data from an Agent enrolled on the wrong machine, an administrator can select **Also clear this Agent’s monitoring data** when retiring it. Until a replacement connects, **Clear monitoring data** is also available on the **Agent** tab.

This permanently deletes the most recently retired Agent’s metric snapshots, samples, rollups and SMART data. It preserves data from earlier Agents, alert events, audit logs and asset settings.

## Certificates

Administrators can check the Panel CA, Agents and any registered [Sandbox Connector](ai-workspace.md) under **Settings → Certificate management**. If no Connector is registered, only Agents need to confirm.

The Panel CA is valid for ten years. Node certificates are valid for up to one year and renew automatically when 30 days or less remain and the node is online. If a node certificate expires with its issuing CA, switch to the new CA early enough for the node to renew.

### CA rotation

Upgrade older Connectors before starting and keep nodes online where possible. An administrator initiates each step in **Certificate management**.

1. **Prepare for CA rotation**. The Panel creates a new CA and continues issuing certificates with the old one. Wait for nodes to save and acknowledge trust in both CAs.
2. **Switch CA issuance**. Nodes renew their certificates using their existing keys. The Connector finishes accepted tasks before reconnecting with its new certificate. Wait for every node to confirm both **Trust saved** and **Current CA certificate**.
3. **Remove old CA trust**. Nodes now trust only the new CA. Wait for each node to confirm again.
4. **Complete rotation**. The Panel retires the old CA. Nodes with only the old certificate can no longer reconnect.

If an offline Connector blocks rotation, restore its connection when possible. Once disconnected with no activity for 45 seconds, it can be skipped if every Agent meets the current requirements. An administrator must explicitly confirm each affected step. The audit log records the decision. Skipping preserves the original key binding and volumes. If the old certificate becomes invalid, re-register using that key. To retire the node permanently, [revoke the Sandbox](ai-workspace.md#revoke-a-sandbox).

If the certificate expires or the old CA is retired while the Connector is offline, generate a new registration command for the original node under **Settings → AI Workspace**. Keep `/var/lib/opscairn-sandbox/client.key` and run the installer on that node with `--upgrade` and the new token. A new key cannot take over the registered node’s volumes.

## Changing the Panel's address

Agents keep the endpoint they were installed with. If you change `enrollment.agent_endpoint`, only new install commands use the new value. Keep the old address reachable and listed in `agent.tls_sans`, or retire the existing Agents and enroll them again.

## Uninstall

Retire the Agent in the Panel first, so its certificate cannot be used again.

On Linux, the installer removes the service and the program but leaves the identity folder in place:

```sh
tag=v0.4.0  # Use your exact Panel release tag
curl --disable -fsSL --proto '=https' "https://github.com/naluoxi/opscairn/releases/download/$tag/install.sh" | sudo sh -s -- --uninstall
```

There is no uninstaller for macOS and Windows yet. Stop and remove the service, then delete the folder listed above:

On macOS, new installations use the launchd label `io.github.naluoxi.opscairn.agent`. Remote updates and re-enrollment keep the existing label. A manual update with the new installer migrates the old label and preserves the Agent identity. For an older installation, check the plist filename and use `cn.naluoxi.opscairn-agent` below if it still has that name. Run only the commands for your installation mode.

```sh
# macOS LaunchAgent
launchctl bootout gui/$(id -u)/io.github.naluoxi.opscairn.agent
rm ~/Library/LaunchAgents/io.github.naluoxi.opscairn.agent.plist
rm -r ~/Library/Application\ Support/OpsCairn\ Agent

# macOS LaunchDaemon (the hidden _opscairn_agent account stays)
sudo launchctl bootout system/io.github.naluoxi.opscairn.agent
sudo rm /Library/LaunchDaemons/io.github.naluoxi.opscairn.agent.plist
sudo rm -r /Library/Application\ Support/OpsCairn\ Agent
```

```powershell
# Windows, in an elevated PowerShell window
Stop-Service OpsCairnAgent
sc.exe delete OpsCairnAgent
Remove-Item -Recurse "$env:ProgramFiles\OpsCairnAgent"
```
