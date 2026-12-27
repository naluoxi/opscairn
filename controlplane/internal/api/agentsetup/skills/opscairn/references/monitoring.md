# Inspect a host or alert

Start with `asset_list`. Follow `next_offset` only as needed. Select by ID after checking the host name and Agent status. The list can be partial, including when new permissions have just been revoked.

- Use `asset_get_metrics` for the latest sample. With `asset_get_metric_history`, choose a bounded window in minutes and compare sample counts, averages and peaks. Check timestamps, units and gaps before drawing conclusions. Missing data is unknown.
- Use `asset_docker_read` for current container state and configured health. Page through the list or use a complete container ID. Check stale flags, collection errors and truncation. Running status alone does not establish application health.
- Use `asset_smart_read` to inspect cached disk readings. Select an exact returned device ID for `asset_smart_history`. Distinguish disabled collection, absent samples, stale readings and an explicit health failure. These tools neither start a test nor wake disks. A filtered virtual disk may have no SMART history.
- Use `alert_get_context` with the event ID supplied by the user or the Panel. Check the phase, threshold, recovery rules, sample time and evidence limits. Follow the returned SMART cursor only for that incident. Compare nearby history with current metrics. A historical firing event does not establish that the condition still holds.

If the user requested diagnosis only, report evidence and recommended checks without applying changes.

## Register a host or SSH connection (administrator)

- With `assets.create`, check `asset_list` when available, then call `asset_create` with the approved name and address. Use an existing `group_id` only if known. This registers inventory only. Preserve the returned `host_id`. A limited grant needs the new host selected in Settings before adding SSH. Do not switch grants to bypass this restriction.
- With `credentials.manage`, use `credential_list` for metadata (pass `next_offset` as `offset` for more entries) and `credential_get_public_key` for an existing SSH key's public part. Check the account and ID. Do not use an existing password credential by ID.
- For a new key, obtain explicit user authorization and call `credential_generate_ssh_key` with name and username (default `ed25519`, optional `rsa4096`). The Panel retains the private key. Record `credential_id` and confirm the fingerprint. A managed key is distinct from a temporary gateway certificate.
- Obtain explicit authorization to grant login on the target account. Use an already authorized channel to append the exact returned public key once to that account's `authorized_keys`, preserving existing entries and restrictions. Verify the fingerprint. Without such access, give the public key to the administrator and wait for deployment.
- With `asset_add_ssh_connection` specify `host_id`, connection name, address and port. Choose **one** method. Use `credential_id` alone for a managed SSH key (both scopes required), or `username` and a known `password` explicitly approved for storage. A new password credential named after the host is saved in credential management. Never submit a private key.
- Omit `gateway` for direct access, otherwise specify exactly one authorized `agent_host_id` or `ssh_connection_id` within it. For a gateway use a literal IP address reachable from that gateway. Verify the returned connection ID and test status. If testing fails, report the saved entry and investigate before further changes.
