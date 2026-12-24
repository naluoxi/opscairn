# SSH access

[Hosts](hosts.md) · [简体中文](zh-CN/ssh-gateway.md)

## Enable the server

The Panel includes an SSH server. It starts disabled. An administrator sets **Settings → SSH server** after configuring `CREDENTIALS_MASTER_KEY`. Keep the master key together with a separate backup of PostgreSQL. The Panel uses it to protect the server’s Ed25519 host key.

Set the listen IP and port inside the Panel’s network namespace, then set the hostname and port clients actually reach. The defaults are `127.0.0.1` and `2222`. For Docker, listen on `0.0.0.0` inside the container and publish TCP on a trusted interface. For example, add the following entry to the Panel service’s `ports` list and recreate the container.

```yaml
- "${OPSCAIRN_LAN_IP}:2222:2222"
```

Use a separate TCP listener for a load balancer. An HTTP reverse proxy for `/api/` only carries the management requests. Check for **Listening** before connecting. If the port is busy, release it or choose another. The Panel retries automatically.

## Sign in

In **Settings → SSH access → Public keys**, add one line from an OpenSSH `.pub` file. Keep the private key on your device. Ed25519, ECDSA and 2048–8192-bit RSA keys are supported. OpsCairn discards comments and rejects certificates, multiple keys and `authorized_keys` options. Adding or revoking a key requires identity verification. Verify the key with `ssh-keygen -lf ~/.ssh/id_ed25519.pub`.

Public keys identify an account. Its current Agent terminal and individual SSH terminal permissions determine access. Host visibility alone grants no terminal. Enabling TOTP for key logins requires an enrolled authenticator and an interactive client. Administrators can separately enable keyboard-interactive authentication with the account password and, if enrolled, TOTP. Plain SSH password authentication is disabled.

## Open a terminal

Open **Connection commands**, choose a route, and compare the server fingerprint with the one shown by OpenSSH before trusting it. The username before the first `+` is your OpsCairn login. An Agent runs a shell as its service account. A saved SSH connection uses its configured remote account and verified host key.

```sh
ssh -p 2222 admin+001+02@ops.example.com
ssh -p 2222 admin+001@ops.example.com
ssh -p 2222 admin@ops.example.com
```

The first command selects [host 001, connection 02](hosts.md#ssh-access-numbers). Leading zeros are optional. The second selects the only authorized connection on that host or opens a menu. Offline routes still count. The third opens the menu. Type `/name` to search, `001+02` to choose, or `q` to exit. A selection lasts for the whole SSH connection. Use the full login and `ControlPath none` for saved configurations.

Only interactive PTY shells are supported. Remote exec, SFTP, SCP, X11, agent forwarding and Unix socket forwarding are disabled. SSH access does not mount personal space.

## Disconnect and recover

Close your own connections in **SSH access → Active connections**. Administrators can disconnect anyone under **SSH server**. Changes to server settings and host key rotation close existing connections. Verify a rotated fingerprint through the trusted console before updating known hosts. Revoking a key, losing terminal access or replacing the selected connection identity ends affected sessions. The default idle timeout is 30 minutes, with up to 20 connections per user. Filter the audit log by **SSH server** to review access.

Migrations 014 and 015 add login keys, server settings and expiring connection records. Existing host permissions stay in place. Disable the listener before rollback. Restore matching Panel and database versions and review keys revoked since the backup before enabling access.
