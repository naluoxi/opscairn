# Temporary SSH access

Use this flow for a requested terminal, remote command, file transfer or [port forward](port-forwarding.md). First check where the client can run OpenSSH, keep private files and manage the process. Run the client with local tools only. MCP Shell runs on the managed host. A cloud worker has its own loopback. If local execution is unavailable or an interactive terminal needs a TTY you do not have, explain the limitation before requesting a certificate.

## Select one route

The user must grant `ssh.certificates` and access to the host. Shell scope is independent. An administrator must enable SSH access for this account, the SSH server and certificate issuance. Call `asset_list`, then `asset_list_execution_targets` with the returned `work_id` and exact `host_id`. Pass that work ID on every follow-up. Check `data.ssh_gateway.items`. When `data.ssh_gateway.next_offset` is non-null, pass it as `offset` with the same host ID to fetch the next page. Verify the Agent identity or the saved SSH account, current terminal access and the requested capability. Check `exec_available` for commands, `rsync` and `scp -O`, or `sftp_available` for SFTP and modern `scp`. The remote account must also support the operation. Resolve ambiguous names before proceeding. Stay on this route.

## Request a certificate

1. Create a private temporary directory on the client. On POSIX, run the following in a dedicated local shell, stopping on any error.

   ```sh
   umask 077
   dir=$(mktemp -d) || exit 1
   ssh-keygen -q -t ed25519 -N '' -C '' -f "$dir/key" || exit 1
   ssh-keygen -lf "$dir/key.pub" -E sha256
   ```

2. Use only `key.pub` as the public key. Keep the one-time private key out of model context, tool inputs, logs and the Panel. Call `ssh_issue_certificate` with `host_id`, `transport` (`agent` or `ssh`), `public_key` and, for SSH only, the exact `connection_id`. Use string IDs from inventory. Omit `private_key`, `reason` and any forwarding or permission fields. Optional `ttl_seconds` defaults to 1800 unless configured otherwise. The maximum is 86400 seconds, subject to administrator policy and the grant's remaining lifetime. Do not renew automatically.
3. Record `data.certificate_id` and `data.expires_at`. Verify `data.key_fingerprint` against the local public key. Save `data.certificate` as `user-cert.pub` in the same directory. Use `ssh-keygen -L -f "$dir/user-cert.pub"` to check the public key, principal and validity.

## Connect

Use the trusted Panel response's `data.public_host`, `data.public_port` and complete `data.login` as `host`, `port` and `login`. Never shorten the login or build it from display names. Write one line to `$dir/known_hosts` with the host, a space and `data.host_key`. Use `[host]:port` for ports other than 22. Compare `ssh-keygen -lf "$dir/known_hosts" -E sha256` with `data.fingerprint`. Stop on any mismatch, including a changed trusted host key.

Pass values as separate arguments. Never evaluate returned text as shell code. For a terminal, use a local TTY and no remote command.

```sh
ssh -F none -o BatchMode=yes -o IdentitiesOnly=yes -o IdentityAgent=none \
  -o ControlMaster=no -o ControlPath=none -o StrictHostKeyChecking=yes \
  -o GlobalKnownHostsFile=/dev/null -o "UserKnownHostsFile=$dir/known_hosts" \
  -o PreferredAuthentications=publickey \
  -o "CertificateFile=$dir/user-cert.pub" -i "$dir/key" \
  -p "$port" -l "$login" -t -- "$host"
```

Use only the requested operation on this route. Certificate login needs no password or TOTP. Keep the same identity, certificate, host key and connection isolation options for all clients.

- For a command or a pipe use `ssh -T` without `-t`. Provide an explicit remote command to consume data. Otherwise the remote shell reads stdin as a script. Check stderr and exit status. Never retry an uncertain operation automatically.
- For `sftp` and `scp` use `-P` for the port and `login@host` for the destination. OpenSSH 9 and later use SFTP by default. Use `scp -O` only on explicit request with a trusted remote path and remote `scp` installed.
- For `rsync`, check both ends have the program and use the pinned SSH transport with `-e`.

## Recover and close

If the response is lost, call `ssh_list_certificates` on the same grant with the local public key’s SHA256 `fingerprint`. Keep the same `work_id` and pass `next_cursor` as `cursor` until it is null. Match the entry's `fingerprint` to the **client key** and verify the login and issue time. Use its `id` as the certificate ID. Revoke a confirmed orphan before replacing it. Never repeat an uncertain issuance.

On completion or failure, stop only the owned process, call `ssh_revoke_certificate` with `certificate_id` and remove the temporary files. Verify that the entry's `status` is `revoked` or `expired`. Listing and revoking remain available when issuance is disabled. If authorization is lost, report the outstanding certificate and direct the user to **SSH access** to revoke it. Expiry and revocation close active connections.
