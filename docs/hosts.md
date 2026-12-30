# Hosts and remote access

[Docs](README.md) · [简体中文](zh-CN/hosts.md)

Add hosts under **Assets**. A host can have an Agent, several SSH connections, and RDP and VNC connections. Its page shows only the tools that its connections, its operating system and your grants allow.

Drag a row by its handle, or focus the handle and press ↑ or ↓. The order is saved for your account only. When you filter by group or search, only visible hosts change places. Hidden hosts keep their positions.

The workspace follows this order within each group. The Dashboard lists online hosts first, then offline hosts, keeping your order within each set. Alert badges do not affect the order.

![The reorder handle on bookshop-reports after moving it above bookshop-db](assets/en/assets.webp)

## Connect a host

- **Agent:** on the host's **Agent** tab, generate an install command and run it on the host. See [Agents](agents.md).
- **SSH:** save a password or private key under **Credentials**, then add a connection on the host's **SSH** tab. The Panel records the host key when you add the connection. If the key changes later, the connection is blocked until an admin compares the old and new fingerprints and trusts the new key.

## SSH access numbers

See [SSH access](ssh-gateway.md) to manage personal login keys.

Each host has a unique number such as `001`. Its Agent and saved SSH connections share a second sequence starting at `01`. Both numbers grow beyond the initial width. Deleting a connection leaves a gap. Re-enrolling the Agent on the same host keeps its number but replaces its identity.

Migration 013 assigns numbers in creation order, using IDs to break ties. Back up PostgreSQL before upgrading. Restore the matching database backup and Panel version together if you roll back. Keep the counters in the backup to avoid reassigning old addresses.

## Monitoring

The **Dashboard** shows Agent availability, unresolved alerts, live uplink rates and monitored assets. The network chart and traffic ranking use the 24 hours ending at the most recent 5-minute boundary and include records for hosts visible to your account. The ranking orders hosts by their combined recorded upload and download bytes. Storage shows your personal space usage and quota. Administrators can also see the size of the Panel's PostgreSQL database.

On phones, tap a status next to the ring to scroll to matching assets. Tap the × beside the selected status to remove that filter and keep your search. Host details show the latest sample and trends above the system and hardware information.

Open a host for CPU, memory, disk and network figures and charts covering anything from the last hour to the last 30 days. The Panel keeps raw samples for 24 hours, 1-minute averages for 7 days and 5-minute averages for 30 days.

**TCP / UDP connection counts** exclude Unix sockets. A dash means the value is unavailable. Older Agents and historical samples keep their original total. Upgrade the Panel before upgrading Agents.

From 6 hours onward, switch between the average and peak upload and download rates in each bucket. The 1-hour chart keeps its original rate view. Hover or tap a point for its time range, rates and recorded totals. The dashed totals stay at bucket ends when you switch. An archive that spans a display boundary stays together, so the point can fall at the end of its last full archive interval.

The Dashboard combines visible hosts in aligned 3-second reporting slots and shows the highest combined rate in each 5-minute bucket. If only rollups remain, their original peak times are unknown and the combined peak is unavailable.

Network charts on host and public node detail pages show upload and download rates on the left and recorded byte totals for the selected window as dashed lines on the right. The Panel can recover the total bytes across a gap when successive reports establish the same host boot and uplink counters. It assigns the difference to the ending sample without reconstructing the intervening speeds. An interval must fit entirely within the window to contribute. Archived sums are excluded if their bucket or any interval in it crosses a window boundary.

![Host details with system information and resource history](assets/en/host.webp)

**Disk health.** Turn on **Collect disk health** when editing the host. The Agent reads SMART data with smartmontools 7 or later (7.3 or later for ATA disks) on Linux, Windows and macOS. On macOS it can only read built-in NVMe drives.

On Linux and Windows, the Agent checks each device and skips SMART collection for disks it can identify as virtual. Physical drives passed through to a virtual machine remain eligible. Filesystem capacity and usage monitoring continue as usual. If the Agent skips every disk, the disk health list is empty.

![Disk health table with the health, temperature and reference lifespan of three disks](assets/en/smart.webp)

**Alerts.** Admins enable rules under **Settings → Alert settings**: Agent data timeout, CPU, memory and root disk usage, and SMART health. Every rule starts disabled, and each one can be overridden per host. Notifications go to a webhook with a JSON body you define and a shared token in the `X-OpsCairn-Token` header. A failed delivery is retried twice. Before planned work, put the host into **Maintenance** for 30 minutes, an hour or until a time you choose. Alerts are still recorded, but no notifications are sent.

**Public status page.** Under **Settings → Public monitoring**, an admin can publish selected hosts under public names. Visitors open `/status` without signing in and see each host's state, resource usage, uptime and traffic.

## Remote access

- **Terminal.** Through the Agent (a shell on Linux and macOS, PowerShell or cmd on Windows) or through SSH. Select some output and press Ctrl+Shift+L to ask Copilot about it.
- **Files.** Browse, upload, download and edit files through the Agent or SFTP. Uploads can be up to 1 GiB, and text files up to 1 MiB open in the editor. Files can also be copied between hosts and your personal space.
- **Desktops.** VNC works in the browser without extra setup. RDP is off by default: set `rdp.enabled: true` in `config.yaml` and restart the Panel, which then starts its bundled guacd. The RDP server's certificate is pinned on the first connection.
- **Docker.** Available on Linux and macOS hosts whose Agent can reach the Docker socket. Viewing containers, reading their logs and starting, stopping or restarting them are separate grants.
- **Gateway.** SSH, database, VNC and RDP connections can go through an Agent host or an SSH host to reach a TCP service that only that host can see. A gateway is a single hop, and the target must be an IP address.
- **Personal space.** Each user gets a folder on the Panel's volume with a soft quota, 10 GiB by default. It is off until you set `personal_space.enabled: true`. Once **Allow Linux / macOS terminal to mount personal space** is on for a host, users can mount the folder from a terminal on Linux hosts with `mount.cifs` and on macOS hosts. In RDP sessions it appears as `\\tsclient\OpsCairn`. See the [configuration example](configuration.md#enable-personal-space).

Starting with Agent v0.5.0, the workspace edits existing text files in place on Linux, macOS and Windows, preserving the file’s ACLs and extended attributes. The built-in AI and MCP text read and edit tools require a Linux or macOS Agent running as root. Upgrading the Panel alone leaves older Agents’ save behavior unchanged. SFTP over SSH still saves edits using a temporary file and an atomic rename.

In-place edits require write access to the file itself. Other processes may see partial content during a save. After a power loss or disconnect, the remote file may have changed even if the workspace shows **Save failed**. Copy your draft, then reopen the file and check its contents. If the Agent is updating, you can click **Save** again after the update finishes.

On macOS, the Agent creates temporary mount points in a private directory under `/private/var/tmp`. Identity and state files stay in the installation directory. When you mount or unmount personal space, macOS may ask you to allow the Agent to access network volumes. Confirm the request on the Mac. You may see the prompt again after an update.

## Transfer host files in an AI conversation

The [built-in AI](ai.md) can transfer one regular file at a time over an authorized Agent or SSH/SFTP connection. These tools work in interactive chats even when personal space and AI Workspace are disabled.

- To upload, attach a file or reference one from your library and specify the host and full destination path. For example, “Send this package to `/srv/releases/app.zip` on the test server.” The `asset_import_file` tool creates a new file in an existing directory and never overwrites a file. SFTP uploads require server support for hard links.
- To download, ask “Send me `/var/log/app.log` from the test server.” The `asset_export_file` tool stores the encrypted file in your library and provides a download in the chat. The transfer tools return only metadata such as file name, path, size and file ID to the model.

For Windows Agent transfers, a drive path such as `C:\Reports\daily.csv` appears in the approval as `/C:/Reports/daily.csv`.

The default limit is 1 GiB per file, subject to the administrator’s library settings. Both operations follow the conversation’s approval mode and are audited. Sending a file delivered from one host to a different host always requires manual confirmation, even in Full Access mode. If a transfer is interrupted and the outcome is uncertain, check the destination or library before retrying.
