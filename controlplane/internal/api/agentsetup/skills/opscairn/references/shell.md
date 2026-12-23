# Run and follow a command

1. Select a host via `asset_list` and inspect `asset_list_execution_targets`. Check the Agent shell or the exact saved SSH connection. Never change transport to recover from a denial or offline Agent without a new decision from the user.
2. Call `asset_execute_shell` with the current `work_id` from inventory. Use exactly the fields in the matching row. Use an absolute `cwd` for a new shell. Local shell options such as `workdir` and `timeout` are unsupported.

   | Call | Fields |
   | --- | --- |
   | New Agent shell | `work_id`, `host_id`, `transport: "agent"`, `cwd`, `command` |
   | New SSH shell | `work_id`, `host_id`, `transport: "ssh"`, `connection_id`, `cwd`, `command` |
   | Continue either session | `work_id`, `session_id` from `data.session.id`, `command` |

3. A persistent Agent shell retains its working directory, variables and functions. Use POSIX syntax on Linux and macOS, and PowerShell with an absolute drive or UNC path on Windows. Avoid terminating or replacing the outer shell. SSH runs a fresh POSIX shell per command, so keep dependent steps together.
4. Check the exit code, output truncation, state preservation and whether the outcome is known. After ten seconds a running job may return its ID and partial output. Keep its session free until it finishes. Follow the original command with `execution_get_output` using `work_id` and `execution_id`.

Use `execution_list` to recover active background commands within the same work and `execution_get_status` to inspect a session. Use `execution_cancel` only for the intended job, then verify the final status. A cancellation request can race with completion and cannot reverse prior effects. Close an idle session with `execution_close_session` when its state is no longer needed.
