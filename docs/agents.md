# Agents

[Docs](README.md) · [简体中文](zh-CN/agents.md)

An Agent is a small service that runs on each managed host. It connects out to the Panel on port 9091 over mutual TLS, reports metrics every 3 seconds, and carries terminal sessions, file transfers, Docker actions and approved AI commands. Hosts can also be managed over SSH without an Agent; see [Hosts and remote access](hosts.md).

## Platforms

| OS | Architectures | Installed as |
| --- | --- | --- |
| Linux | amd64, arm64, armv7 | A root service under systemd, OpenRC, SysVinit, BusyBox init or OpenWrt procd |
| macOS | amd64, arm64 | A LaunchAgent for the signed-in user, or a LaunchDaemon when installed with `sudo` |
| Windows | amd64, arm64 | The `OpsCairnAgent` service, running as LocalService |

The Panel image contains the installers for all seven builds, made from the same commit as the Panel itself.

## Install

Open the host under **Assets**, go to its **Agent** tab, choose the operating system and generate a command. The command contains a one-time enrollment token that stays valid for 24 hours. **Allow remote updates** is selected by default on all three platforms. Clear it before generating the command if you want to update only on the host.

- **Linux:** run the command as root or with `sudo`. The host needs bash, curl, tar, sha256sum and flock.
- **macOS:** run it in Terminal. As a normal user it installs a LaunchAgent, which needs a logged-in desktop session. With `sudo` it installs a LaunchDaemon that runs as the hidden `_opscairn_agent` account.
- **Windows:** run it in an elevated Windows PowerShell 5.1 window on 64-bit Windows.

The host shows as online within a few seconds.

## Files and logs

| Install | Program and identity | Log |
| --- | --- | --- |
| Linux | Program in `/usr/local/lib/opscairn-agent/`, identity in `/var/lib/opscairn-agent/` (`/etc/opscairn-agent/` on OpenWrt) | `journalctl -u opscairn-agent` under systemd, `logread` on OpenWrt, otherwise `agent.log` in the identity folder |
| macOS LaunchAgent | `~/Library/Application Support/OpsCairn Agent/`, identity in its `state/` folder | `agent.log` in the same folder |
| macOS LaunchDaemon | `/Library/Application Support/OpsCairn Agent/`, identity in its `state/` folder | `agent.log` in the same folder |
| Windows | `%ProgramFiles%\OpsCairnAgent\`, program in `bin\` and identity in `state\` | No log file yet |

The identity folder holds the Agent's certificate and private key. Keep it when you update or reinstall the Agent. If it is lost, the host has to enroll again as a new Agent.

## Update

The Panel uses the Agent bundled in its image, including release candidates. You can skip intermediate versions. As an administrator, edit the host under **Assets** and open **Agent** to see the reported version, target and progress. Refreshing the page restores the current task.

### Remote updates

Standard Linux, macOS and Windows installations can update to a newer version for the same operating system and architecture. The Agent downloads and verifies the package over its existing mutual TLS connection. No additional inbound port is needed.

Allowing remote updates means trusting the Panel to supply executable code. Protect the Panel and its image source. The new version runs under the existing service account.

- On Linux the service runs as root.
- On macOS the LaunchAgent runs as the logged-in user and the LaunchDaemon runs as `_opscairn_agent`. The installed launcher starts the confirmed version in `state/active-agent` after a remote update.
- On Windows the service runs as LocalService. The installer grants its service SID permission to update the program in `bin\` and start the OpsCairnAgent service.

### Update controls

- **Automatic updates** are enabled by default for each host. The Panel queues an update for 15 minutes after discovery, then waits for tasks and connections such as terminals, file transfers, tunnels and database sessions to finish. Turning this off cancels queued automatic updates. Administrators can still update immediately.
- **Update now** can start a queued automatic update early. Once confirmed, it proceeds without waiting and **may interrupt active tasks and connections**. While the update runs, the Agent rejects new tasks and connections. Try again when the update finishes.
- **The host setting takes precedence.** Clearing **Allow remote updates** adds `--disable-remote-update` to the installer command (`-DisableRemoteUpdate` on Windows). This blocks both automatic and immediate updates. The Panel still shows the host preference but cannot override the local setting. The current installers preserve the restriction across manual reinstalls and downgrades.

To allow remote updates again, edit the manual update or reinstall command on the host. On Linux and macOS, add `--enable-remote-update` to the installer arguments before `; else`. On Windows append `-EnableRemoteUpdate` to the PowerShell command. Remove any disable option first.

### Manual updates and migration

Older Agents need one manual update first. Check the target version and **Allow future remote updates**, choose **View update command**, then run the command on the host. On macOS use the original login account for a LaunchAgent or an administrator shell for a LaunchDaemon. On Windows run PowerShell as administrator. The installer migrates recognized standard service definitions and preserves the identity and endpoint. Maintain custom services through their original deployment procedure. The installer preserves systemd overrides, which prevent remote updates.

If a Linux Agent does not report its installation method, the Panel only offers a manual upgrade to a newer version. The command checks the running systemd service, binary, version, and Agent identity before replacing anything. For other installation methods, use the original deployment procedure.

For a standard installation, the tab also offers a reinstall command when the versions match, or a downgrade command showing both versions when the bundled Agent is older. These commands include `--force` (`-Force` on Windows) and preserve the Agent's identity. Development builds do not offer these commands.

When downgrading Linux to a version that lacks the remote update flag, use an installer that supports service template migration. Older installers cannot migrate the new template.

### Failed or unconfirmed updates

- If package verification fails or several hosts fail in succession, the Panel pauses automatic updates for that package. Check the package and recent failures before trying again. **View update command** remains available while an automatic update is queued or paused.
- The Panel must confirm the new version during a trial run. If the trial fails, the Agent attempts to return to the previous version. Check the cause before retrying manually. Automatic rollback is not guaranteed after replacement. Rolling back the Panel does not downgrade the Agent.
- If you see **Update outcome unconfirmed**, check the service, running version and logs on the host and allow time for reconnection. Select **Mark unsuccessful** only after confirming the update failed and will not resume. This closes the task on the Panel and cannot undo actions already sent. If the service will not start, preserve the identity folder and any program backups, such as `.opscairn-agent.previous` on Linux, `state/.opscairn-agent.previous` on macOS and `bin\previous.exe` on Windows. Verify the backup version and service arguments before restoring locally.
- If a **manual Linux update** fails, the installer tries to restore the previous program and service definition together. If interrupted and prompted to recover, use the same verified installer and run `sudo bash install.sh --recover-service-update` with that option alone. This command only recovers interrupted manual updates.

## Retire or replace an Agent

**Retire Agent** on the **Agent** tab revokes the Agent's certificate and disconnects it. Nothing is removed from the host. To move the asset to a new machine, or to reinstall after the identity folder was lost, retire the old Agent first. The tab then offers a replacement command that enrolls the new Agent under the same asset.

## Certificates

Agent certificates are valid for one year and renew automatically when 30 days remain. The Panel's certificate authority is valid for ten years and can be rotated under **Settings → Agent certificate**.

## Changing the Panel's address

Agents keep the endpoint they were installed with. If you change `enrollment.agent_endpoint`, only new install commands use the new value. Keep the old address reachable and listed in `agent.tls_sans`, or retire the existing Agents and enroll them again.

## Uninstall

Retire the Agent in the Panel first, so its certificate cannot be used again.

On Linux, the installer removes the service and the program but leaves the identity folder in place:

```sh
curl -fsSL -o install.sh http://<PANEL_IP>:8080/api/agent/install.sh
sudo bash install.sh --uninstall true
```

There is no uninstaller for macOS and Windows yet. Stop and remove the service, then delete the folder listed above:

```sh
# macOS LaunchAgent
launchctl bootout gui/$(id -u)/cn.naluoxi.opscairn-agent
rm ~/Library/LaunchAgents/cn.naluoxi.opscairn-agent.plist
rm -r ~/Library/Application\ Support/OpsCairn\ Agent

# macOS LaunchDaemon (the hidden _opscairn_agent account stays)
sudo launchctl bootout system/cn.naluoxi.opscairn-agent
sudo rm /Library/LaunchDaemons/cn.naluoxi.opscairn-agent.plist
sudo rm -r /Library/Application\ Support/OpsCairn\ Agent
```

```powershell
# Windows, in an elevated PowerShell window
Stop-Service OpsCairnAgent
sc.exe delete OpsCairnAgent
Remove-Item -Recurse "$env:ProgramFiles\OpsCairnAgent"
```
