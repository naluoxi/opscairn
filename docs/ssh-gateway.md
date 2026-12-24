# SSH access

[Hosts](hosts.md) · [简体中文](zh-CN/ssh-gateway.md)

## Personal login keys

In **Settings → SSH public keys**, choose **Add public key**. Give the key a name and paste one line from your OpenSSH `.pub` file. Keep the private key on your device. OpsCairn accepts Ed25519, ECDSA and 2048–8192-bit RSA public keys. It discards comments and rejects certificates, multiple keys and `authorized_keys` options.

Verify your identity when adding or revoking a key. Compare the displayed fingerprint with `ssh-keygen -lf ~/.ssh/id_ed25519.pub`. Revoke a lost device’s key here. To review changes, filter the audit log by **SSH server**.

The key identifies your OpsCairn account. The account’s existing Agent terminal and individual SSH terminal grants determine which connections are available. Viewing a host alone grants no terminal access. Adding a public key does not change remote accounts or start a listener.

## Upgrade

Migration 014 adds an empty table for login keys. Existing account and host grants stay in place. Back up PostgreSQL before upgrading. To roll back, restore the matching Panel version and database backup, then review keys revoked since that backup before enabling access.
