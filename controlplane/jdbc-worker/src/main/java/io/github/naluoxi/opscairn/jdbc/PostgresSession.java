package io.github.naluoxi.opscairn.jdbc;

import java.io.IOException;
import java.io.StringReader;
import java.nio.charset.StandardCharsets;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.LinkedHashMap;
import java.util.Map;

/** Application-owned paging of unchanged JDBC ResultSets on their original connection. */
final class PostgresSession {
  private static final int PAGE_ROWS = 100;
  private final Connection connection;
  private final Class<?> baseConnection;
  private final Class<?> resultMetadata;
  private final Map<Long, Cursor> cursors = new LinkedHashMap<>();
  private long nextCursor;

  private static final class Cursor {
    final long id;
    final Statement statement;
    final ResultSet rows;
    long page;

    Cursor(long id, Statement statement, ResultSet rows) {
      this.id = id;
      this.statement = statement;
      this.rows = rows;
    }
  }

  PostgresSession(Connection connection) throws Exception {
    this.connection = connection;
    ClassLoader loader = connection.getClass().getClassLoader();
    baseConnection = Class.forName("org.postgresql.core.BaseConnection", true, loader);
    resultMetadata = Class.forName("org.postgresql.PGResultSetMetaData", true, loader);
  }

  private static Object invoke(Method method, Object target, Object... arguments) throws Exception {
    try {
      return method.invoke(target, arguments);
    } catch (InvocationTargetException error) {
      if (error.getCause() instanceof Exception) throw (Exception) error.getCause();
      throw error;
    }
  }

  String state() throws Exception {
    return invoke(baseConnection.getMethod("getTransactionState"), connection).toString();
  }

  void cancel() throws Exception {
    invoke(baseConnection.getMethod("cancelQuery"), connection);
  }

  void begin() throws Exception {
    // Send BEGIN once before switching the JDBC flag; otherwise the driver
    // would prepend an implicit BEGIN to this explicit command.
    try (Statement statement = connection.createStatement()) {
      statement.execute("BEGIN");
    }
    connection.setAutoCommit(false);
    if (!state().equals("OPEN")) throw new IOException("transaction not opened");
  }

  void diagnostic(SQLException error, Worker.Reply reply) throws Exception {
    ClassLoader loader = connection.getClass().getClassLoader();
    Class<?> errorType = Class.forName("org.postgresql.util.PSQLException", true, loader);
    if (!errorType.isInstance(error)) return;
    Object nativeError = invoke(errorType.getMethod("getServerErrorMessage"), error);
    if (nativeError == null) return;
    Class<?> type = Class.forName("org.postgresql.util.ServerErrorMessage", true, loader);
    reply.message = diagnosticText((String) invoke(type.getMethod("getMessage"), nativeError), reply);
    reply.severity = diagnosticText((String) invoke(type.getMethod("getSeverity"), nativeError), reply);
    reply.detail = diagnosticText((String) invoke(type.getMethod("getDetail"), nativeError), reply);
    reply.hint = diagnosticText((String) invoke(type.getMethod("getHint"), nativeError), reply);
    reply.position = (Integer) invoke(type.getMethod("getPosition"), nativeError);
  }

  private static String diagnosticText(String text, Worker.Reply reply) {
    Worker.Cell value = Worker.characters(new StringReader(text == null ? "" : text),
        Math.min(65536, Math.max(0, reply.budget / 6)));
    reply.budget -= value.data.length * 6;
    return new String(value.data, StandardCharsets.UTF_8);
  }

  void execute(Worker.Job job, Worker.Reply reply, String sql, int parameters,
      int timeout, int maxRows, int maxCell, int maxBytes, boolean analyzed, boolean pageable) throws Exception {
    if (pageable && cursors.size() >= 32) {
      reply.code = "jdbc_busy";
      return;
    }
    boolean prepared = parameters != 0 || analyzed;
    Statement statement = prepared ? connection.prepareStatement(sql) : connection.createStatement();
    boolean retained = false;
    try {
      statement.setFetchSize(1);
      statement.setQueryTimeout(Math.max(1, (timeout + 999) / 1000));
      if (!prepared) statement.setEscapeProcessing(false);
      Worker.bindParameters(job.body, prepared ? (PreparedStatement) statement : null, parameters);
      if (job.body.available() != 0) throw new IOException("trailing input");
      if (job.cancelled.get()) {
        reply.code = "jdbc_cancelled_not_dispatched";
        return;
      }
      job.statement = statement;
      if (analyzed) {
        Class<?> pgStatement = Class.forName("org.postgresql.PGStatement", true,
            connection.getClass().getClassLoader());
        invoke(pgStatement.getMethod("setPrepareThreshold", int.class), statement, 1);
        ((PreparedStatement) statement).getMetaData();
      }
      reply.dispatched = true;
      boolean hasRows = prepared ? ((PreparedStatement) statement).execute() : statement.execute(sql);
      if (hasRows) {
        Cursor cursor = new Cursor(++nextCursor, statement, statement.getResultSet());
        cursors.put(cursor.id, cursor);
        retained = true;
        readPage(cursor, reply, maxRows, maxCell, maxBytes);
        if (!pageable && reply.cursor != 0) {
          // Fixed backend/catalog queries must report an incomplete prefix;
          // only user-facing pageable requests retain the original cursor.
          reply.moreRows = cursor.rows.next();
          close(cursor.id);
          reply.cursor = 0;
          reply.cursorPage = 0;
        }
      } else {
        reply.affected = statement.getLargeUpdateCount();
      }
    } finally {
      job.statement = null;
      if (!retained) statement.close();
    }
  }

  void fetch(Worker.Job job, Worker.Reply reply, long id, long expectedPage,
      int maxCell, int maxBytes) throws Exception {
    Cursor cursor = cursors.get(id);
    if (cursor == null || cursor.page != expectedPage) {
      reply.code = "jdbc_conflict";
      return;
    }
    job.statement = cursor.statement;
    reply.dispatched = true;
    try {
      readPage(cursor, reply, PAGE_ROWS, maxCell, maxBytes);
    } finally {
      job.statement = null;
    }
  }

  private void readPage(Cursor cursor, Worker.Reply reply, int maxRows, int maxCell, int maxBytes) throws Exception {
    if (maxRows == 0) {
      // A batch can defer an unopened result grid when its shared first-page
      // budget is exhausted. The first explicit fetch still starts at row 1.
      reply.cursor = cursor.id;
      return;
    }
    // Consume the page number before touching the ResultSet. A lost response
    // must never permit advancing the same page a second time.
    reply.cursorPage = ++cursor.page;
    reply.budget = maxBytes - 512;
    ResultSetMetaData metadata = cursor.rows.getMetaData();
    int columns = metadata.getColumnCount();
    if (columns < 1 || columns > 4096) throw new IOException("invalid column count");
    for (int column = 1; column <= columns; column++) {
      String name = metadata.getColumnLabel(column);
      String type = metadata.getColumnTypeName(column);
      String schema = (String) invoke(resultMetadata.getMethod("getBaseSchemaName", int.class), metadata, column);
      String table = (String) invoke(resultMetadata.getMethod("getBaseTableName", int.class), metadata, column);
      String source = (String) invoke(resultMetadata.getMethod("getBaseColumnName", int.class), metadata, column);
      String[] description = {name, type, schema, table, source};
      for (String value : description) reply.budget -= value.length() * 6 + 8;
      reply.columns.add(description);
    }
    if (reply.budget < columns * 64) throw new IOException("column budget exceeded");
    while (reply.rows.size() < maxRows && reply.budget >= columns * 64) {
      if (!cursor.rows.next()) {
        close(cursor.id);
        return;
      }
      reply.budget -= columns * 64;
      Worker.Cell[] values = new Worker.Cell[columns];
      for (int column = 0; column < columns; column++) {
        int allowed = Math.min(maxCell, Math.max(0, reply.budget / 6));
        Worker.Cell value = Worker.characters(cursor.rows.getCharacterStream(column + 1), allowed);
        values[column] = value;
        reply.budget -= value.data.length * 6;
        if (value.readError) throw new IOException("value read failed");
      }
      reply.rows.add(values);
    }
    // No lookahead: an exact 100-row last page is closed only when the next
    // explicit fetch discovers EOF. No extra row is evaluated for a count.
    reply.cursor = cursor.id;
  }

  void close(long id) throws SQLException {
    if (id == 0) {
      SQLException failure = null;
      for (long key : cursors.keySet().toArray(new Long[0])) {
        try {
          close(key);
        } catch (SQLException error) {
          if (failure == null) failure = error;
          else failure.addSuppressed(error);
        }
      }
      if (failure != null) throw failure;
      return;
    }
    Cursor cursor = cursors.get(id);
    if (cursor == null) return;
    SQLException failure = null;
    try {
      cursor.rows.close();
    } catch (SQLException error) {
      failure = error;
    }
    try {
      cursor.statement.close();
      cursors.remove(id, cursor);
    } catch (SQLException error) {
      if (failure == null) failure = error;
      else failure.addSuppressed(error);
    }
    if (failure != null) throw failure;
  }
}
