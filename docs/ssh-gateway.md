# SSH access

[Hosts](hosts.md) · [简体中文](zh-CN/ssh-gateway.md)

## Enable the server

The Panel includes an SSH server. It starts disabled. An administrator sets **Settings → SSH server** after configuring `CREDENTIALS_MASTER_KEY`. Keep the master key together with a separate backup of PostgreSQL. The Panel uses it to protect the server’s Ed25519 host key.

The Panel listens on `127.0.0.1:2222` by default. In Docker, bind to `0.0.0.0` inside the container and publish the port on a trusted interface. Set the public host and port to the endpoint clients use.

Use a separate TCP listener for a load balancer. An HTTP reverse proxy for `/api/` only carries the management requests. Check for **Listening** before connecting. If the port is busy, release it or choose another. The Panel retries automatically.

## Allow account access

In **Users and grants → Edit user**, turn on **Allow SSH access**. It defaults to off for every account, including administrators. Turning it off blocks new SSH logins and disconnects that account’s SSH sessions and forwards. Web terminals, asset permissions and other MCP tools remain available.

Migration 018 turns SSH access off for existing accounts and clears SSH sessions. Disable the server before rolling back to a version that does not enforce the account switch.

## Sign in

In **Settings → SSH access → Public keys**, add one line from an OpenSSH `.pub` file. Keep the private key on your device. Ed25519, ECDSA and 2048–8192-bit RSA keys are supported. OpsCairn discards comments and rejects certificates, multiple keys and `authorized_keys` options. Adding or revoking a key requires identity verification. Verify the key with `ssh-keygen -lf ~/.ssh/id_ed25519.pub`.

Public keys identify an account. Its current Agent terminal and individual SSH terminal permissions determine access. Host visibility alone grants no terminal. Public key logins never prompt for TOTP. Administrators can separately enable keyboard-interactive authentication with the account password and, if enrolled, TOTP. Without TOTP, `sshpass` works with the default keyboard-interactive prompt. The server does not offer the SSH `password` method. Interactive shells warn about the risk of public exposure before connecting to a host if the account lacks TOTP.

## Open a terminal

Open **Connection commands**, choose a route, and compare the server fingerprint with the one shown by OpenSSH before trusting it. The username before the first `+` is your OpsCairn login. An Agent runs a shell as its service account. A saved SSH connection uses its configured remote account and verified host key.

Use `username+host+connection` with the [access numbers](hosts.md#ssh-access-numbers). Leading zeros are optional. With the username and host number, the gateway selects the only authorized route or displays a menu. Offline routes count. With just the username, use the menu to navigate with arrow or Vim keys (`j`/`k`, `gg`/`G`, `Ctrl+D`/`Ctrl+U`, `Ctrl+F`/`Ctrl+B`, `H`/`M`/`L`), search live with `/`, open command mode with `:` (`:online`, `:offline`, `:agent`, `:ssh`, `:noh`, `:c`, `:lang`, `:help`, `:q`), refresh with `r`, or enter a route number directly. Interactive menus follow the client's SSH locale (`LC_ALL`, `LC_MESSAGES`, `LANG`), then the account language preference, then English. The route stays fixed for the entire connection. Set `ControlPath none` to avoid reusing a different route.

## Remote commands and file transfers

Use the full login without a PTY. The server skips the menu and TOTP warning. Personal keys, account passwords and temporary certificates use the selected route’s terminal permissions. Upgrade the Agent for these features.

- SSH preserves binary input, separate stdout and stderr, and the remote exit status. With no command, the remote shell reads stdin. The gateway accepts up to 64 KiB of UTF-8 command text. Remote shells such as Windows `cmd.exe` may impose lower limits. Send larger inputs through stdin.
- OpenSSH 9 and later use SFTP for `scp` by default. A saved SSH connection needs an enabled SFTP subsystem. Legacy `scp -O` requires the remote `scp` program. `rsync` must be installed on both ends.

The SSH audit records session status, duration and byte counts. It omits command text, file names and payloads. X11, agent forwarding, Unix socket forwarding and personal space mounts are unavailable.

## Local port forwarding

Choose a route and a forwarding mode under **Connection commands**. Each request uses the selected route’s terminal permission. Upgrade the Agent to support TCP half-close before forwarding. Older Agents still support terminals. For saved SSH routes, the remote sshd must allow the request under `AllowTcpForwarding` and `PermitOpen`.

Use `-L` for local forwarding, `-D` for SOCKS, `-W` for standard input and output, or `-J` for a jump host.

`-L` and `-D` listen on the device running OpenSSH. Test the actual service there. `ExitOnForwardFailure` only confirms that the listener started. The selected host connects to the destination. Use a unicast or loopback IPv4 or IPv6 address. `localhost` maps to `127.0.0.1`. Other hostnames, link-local, unspecified and multicast addresses are rejected. With `-J`, verify the final host key and authenticate to that host separately. Audits record destinations, duration and byte counts. Traffic contents stay out of the log.

## Remote port forwarding

Use `-R` to listen on the selected host and forward connections back to a service on the device running OpenSSH.

Use a fixed port. The server accepts explicit loopback addresses and maps `localhost` to `127.0.0.1`. To expose a service to other machines, an administrator must enable external listens in **SSH server**. Use the selected host’s numeric interface address when possible. A wildcard such as `0.0.0.0` can expose the service on every IPv4 interface. The client chooses the final destination. The Panel can audit the remote listener and connecting peer only.

- Upgrade the Agent for leased listeners. If contact is lost, the Agent closes its sockets when the lease expires.
- For a saved SSH connection, confirm the remote account’s effective `GatewayPorts` in **SSH server → SSH listeners** first. Choose `no` only for `127.0.0.1` or `::1`. Choose `clientspecified` for explicit binds. A server set to `yes` may turn a loopback request into a wildcard and is unsupported. Check `AllowTcpForwarding` and `PermitListen` as well. SSH provides no way to verify the actual bind address in the reply, so clear the confirmation before changing sshd. A change to the connection’s trust version invalidates the confirmation.
- View listeners in **Active connections**. Each connection supports up to eight listeners. Cancel a forward with the OpenSSH control socket or disconnect the owner to close its listeners and streams.

Migration 016 adds the external listen switch, sshd confirmations and a temporary listener registry. External listens start disabled. Stop all listeners and check the remote ports before rolling back the Panel and database.

## Temporary user certificates

Administrators can enable issuance under **Settings → SSH server → Temporary certificates**. The Panel encrypts the separate Ed25519 user CA key with the credential master key. Enabling the CA alone grants nobody access. The server and public key authentication must also be enabled. A client needs an active OAuth grant covering the host and explicit permission to request temporary certificates. The management API has no issuance endpoint.

A client supplies only a fresh Ed25519 public key. The certificate works with its matching private key and the exact full login for the chosen Agent or SSH account. It allows terminals, remote commands, file transfers and port forwarding on that route, subject to current account permissions and server settings. Public key login never requires TOTP. Use a different key for personal login.

The default lifetime is 30 minutes. Set the default and maximum between 1 and 1,440 minutes. Changes to these limits apply to new certificates. Certificates cannot outlive their OAuth grants. **SSH access → Temporary certificates** lists your certificates and lets you revoke one. Revocation or expiry closes its connections and listeners. Disabling issuance or rotating the CA revokes all active temporary certificates. Personal login keys and the server host key are unaffected.

Migration 017 adds the CA, certificate records and session associations. Before rolling back, disable issuance, verify that certificate sessions are closed and restore a matching Panel and database backup. Rotate the CA before re-enabling issuance after a restore to prevent a backup from reviving revoked credentials.

## Disconnect and recover

Close your own connections in **SSH access → Active connections**. Administrators can disconnect anyone under **SSH server**. Changes to server settings and host key rotation close existing connections. Verify a rotated fingerprint through the trusted console before updating known hosts. Revoking a key, losing terminal access or replacing the selected connection identity ends affected sessions. The default idle timeout is 30 minutes, with up to 20 connections per user. Filter the audit log by **SSH server** to review access.

Migrations 014 and 015 add login keys, server settings and expiring connection records. Existing host permissions stay in place. Disable the listener before rollback. Restore matching Panel and database versions and review keys revoked since the backup before enabling access.
