# Query and change a database

## Inspect

Start with `database_list` and use the connection ID to call `database_get_schema`. Confirm the correct database, schema, table and columns. Keep the result small and avoid selecting secrets. For an independent read, pass `database_id` and one supported read-only statement to `database_query_sql`. Limit results explicitly.

## Work in one session

1. Explain the intended change and verify its scope. Check the target rows with a bounded read. Account for the engine's transaction semantics, particularly implicit commits and nontransactional objects.
2. For an explicit transaction, use `database_begin_transaction` with `database_id` or an existing `session_id`. Retain the returned `work_id` and `session.id`. A separate independent query cannot verify uncommitted work.
3. Use `database_execute_sql` with `session_id` and `sql` on that physical connection. Verify each result, affected rows and pending changes in the same session. Starting this tool with a database ID opens a new write-capable session and may commit automatically.
4. Check `database_get_session_context` if the connection state is unclear. Unknown information is not proof of rollback. In MySQL and MariaDB, manual mode may remain active after an implicit commit.
5. Use `database_commit_transaction` only for the intended verified changes. Use `database_rollback_transaction` to abandon pending transactional changes. Use the dedicated tools for transaction boundaries. Verify committed changes with an independent read if available, then call `execution_close_session`.

A lost session cannot be restored by opening another connection. If execution or commit has an unknown outcome, inspect the original receipt and independently observable state before any further change. Never retry a mutation just because the client lost its response.

## Register a connection (administrator)

1. With `database.create`, check for duplicates when `database_list` is available. Registration connects to an existing database. It does not create a database on the server or confer SQL access.
2. Inspect `database_list_drivers` for the engine, installation status and runtime support. Honor an explicit compatible choice. Prefer `builtin` for PostgreSQL. For MySQL and MariaDB prefer installed executable JDBC for persistent sessions. Oracle Thin requires JDBC and a service name.
3. If installation is needed, explain the catalog version and Panel download. Obtain explicit user authorization for installation before calling `database_install_driver` with the exact `driver_id`. Never supply a URL or silently switch drivers. Recheck availability before continuing.
4. Obtain explicit user authorization to save and test the connection. Call `database_create_connection` with name, engine, address, port, database, username, an already known password approved for storage, `tls_mode` and the selected `jdbc_driver_id`. Do not weaken TLS to fix a failure. For a gateway, use a literal target IP and supply exactly one authorized `gateway.agent_host_id` or `gateway.ssh_connection_id`. Omit the gateway for direct access.
5. Report `database_id` and `test_status` separately. Never repeat creation after a failed test or uncertain outcome. A limited grant requires explicit resource selection and appropriate database scopes for subsequent SQL.
