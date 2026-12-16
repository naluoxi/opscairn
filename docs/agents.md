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

Open the host under **Assets**, go to its **Agent** tab, choose the operating system and generate a command. The command contains a one-time enrollment token that stays valid for 24 hours.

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
| Windows | `%ProgramFiles%\OpsCairnAgent\`, identity in its `state\` folder | No log file yet |

The identity folder holds the Agent's certificate and private key. Keep it when you update or reinstall the Agent. If it is lost, the host has to enroll again as a new Agent.

## Update

When the Panel ships a newer Agent, select **View update command** on the host's **Agent** tab and run the command on the host. Both final releases and release candidates support direct updates. You can follow `v0.1.0 → v0.1.1-rc.1 → v0.1.1-rc.2 → v0.1.1` or skip intermediate versions.

If a Linux Agent does not report its installation method, the Panel only offers a manual upgrade to a newer version. The command checks the running systemd service, binary, version, and Agent identity before replacing anything. For other installation methods, use the original deployment procedure.

For a standard installation, the tab also offers a reinstall command when the versions match, or a downgrade command showing both versions when the bundled Agent is older. These commands include `--force` (`-Force` on Windows) and preserve the Agent's identity. Development builds do not offer these commands. On Linux, the updater restores the previous binary if the replacement service fails to start.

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
