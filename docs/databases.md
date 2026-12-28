# Database workspace

[Docs](README.md) · [简体中文](zh-CN/databases.md)

Add databases under **Assets → Database**. These connections are separate from the PostgreSQL database the Panel uses for its own data.

Drag a connection by its handle, or focus the handle and press ↑ or ↓. When you search, only visible connections change places. The workspace uses your saved order, which applies only to your account.

![Database workspace with a query, its results and Copilot](assets/en/database.webp)

## Add a connection

1. Choose PostgreSQL, MySQL, MariaDB or Oracle, and enter the address, port, database (or Oracle service name) and account.
2. If only an internal host can reach the database, choose that host as the gateway and enter the address as seen from that host.
3. Choose a driver. PostgreSQL, MySQL and MariaDB work with the **Built-in driver**. Oracle needs the JDBC driver: select it and click **Download driver**. The Panel downloads the pinned version from Maven Central, checks its SHA-256 hash and keeps it on the Panel's volume. A mirror or proxy for these downloads can be set under **Settings → Database**.
4. Test the connection, save it and grant access to the users who need it.

The database account determines what the workspace and the assistant can read and change. For connections used only for reporting, use a read-only database account.

## Access levels

| Level | PostgreSQL, MySQL, MariaDB | Oracle |
| --- | --- | --- |
| **No permission** | No access | No access |
| **Read only** | Browse schemas and run queries. Writes, manual transactions and session settings are blocked. | Not available |
| **Read/write** | Anything the database account allows | Needed even to browse |

Oracle has no read-only level because a read-only transaction cannot stop autonomous transactions from writing.

## Run SQL

- **Auto-commit.** On MySQL, MariaDB and Oracle each statement commits on its own, so a later error does not undo earlier statements, and DDL commits implicitly.
- **Manual commit.** The session keeps one connection open until you commit or roll back. If the connection drops before the database confirms a commit, the workspace shows **Transaction outcome unknown**. Check the database before you retry.
- **Results** appear as a table or as text. Export them as CSV, or as INSERT statements when they come from a single table. Only the rows already loaded are exported.

## The assistant and SQL

The assistant runs SQL in one of two ways:

- A **read-only query** runs on its own connection inside a READ ONLY transaction. It cannot see changes you have not committed yet in a manual transaction. In PostgreSQL, the database account controls data access. Both the read-only workspace and the AI query tool reject calls to cancel or terminate a backend or change an advisory lock. For MySQL and MariaDB, both reject named lock changes.
- **Executing SQL** in a session uses that session's connection and follows the [execution mode](ai.md#execution-modes) you chose.

Independent read-only queries run without individual approval. PostgreSQL allows queries on `pg_catalog.pg_proc` and `pg_catalog.pg_settings` subject to the account’s privileges. For MySQL and MariaDB, query `information_schema` separately from application tables. Oracle supports `SELECT *` and `SELECT t.*` on application tables. Specify columns explicitly for supported `SYS` catalog views.

The model can receive values returned by an authorized query, including columns named `token`, `password` or `api_key`. Select only the columns needed for the task. Row and result size limits still apply.

Expand a tool call to see the connection, the access mode, the SQL and the rows it returned.

![A read-only query on an independent connection returns the two orders placed after the cutoff](assets/en/ai-sql.webp)
