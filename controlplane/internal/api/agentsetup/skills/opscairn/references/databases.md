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
