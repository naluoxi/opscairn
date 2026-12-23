# Run and follow a command

1. Select a host via `asset_list` and inspect `asset_list_execution_targets`. Check the Agent shell or the exact saved SSH connection. Never change transport to recover from a denial or offline Agent without a new decision from the user.
2. For the first `asset_execute_shell` call, supply `host_id`, `transport` (`agent` or `ssh`), absolute `cwd` and `command`. SSH also needs `connection_id`. Use a narrow read first where useful. The target account may have broad system access.
3. For later calls use the same `work_id`, `session_id` and a new command. Omit inline target fields. A persistent Agent shell retains its working directory, variables and functions. Use POSIX syntax on Linux and macOS, and PowerShell with an absolute drive or UNC path on Windows. Avoid terminating or replacing the outer shell. SSH runs a fresh POSIX shell per command, so keep dependent steps together.
4. Check the exit code, output truncation, state preservation and whether the outcome is known. After ten seconds a running job may return its ID and partial output. Keep its session free until it finishes.

Use `execution_list` to recover active background commands within the same work. Use `execution_get_status` for a session and `execution_get_output` for a specific execution. Use `execution_cancel` only for the intended job, then verify the final status. A cancellation request can race with completion and cannot reverse prior effects. Close an idle session with `execution_close_session` when its state is no longer needed.
