# Read and edit a host file

Use these tools for small existing UTF-8 configuration files on an authorized Agent. An edit requires both `files.read` and `files.write`. Avoid sensitive files and private keys. Symlinks, hard links, special files and protected targets are unsupported.

1. Start a file session with `asset_read_file` using `host_id`, an absolute `cwd` and the absolute `path`. Keep the returned work, session and snapshot IDs. A shell command's output cannot serve as a snapshot.
2. Check the target path, existence and exact text. If absent or outside the task, stop. Choose the smallest unambiguous change that preserves the file's encoding, line endings and surrounding text.
3. Call `asset_edit_file` with the original `work_id`, `session_id`, `snapshot_id`, a nonempty `old_string` and the intended `new_string`. Use `replace_all` only if every matching occurrence should change. Without it, the old text must occur exactly once.
4. Verify the result with `asset_read_file` using the same work, session and path. After a conflict, read the current file and reconsider the edit. After a lost receipt, verify the actual contents before deciding what remains to do. Never replay an uncertain write.

Close the session with `execution_close_session` when finished. An edit alone does not establish that the running service loaded the new configuration. Report whether a reload or validation was actually performed.
