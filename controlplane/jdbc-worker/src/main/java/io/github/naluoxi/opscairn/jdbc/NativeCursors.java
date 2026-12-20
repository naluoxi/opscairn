package io.github.naluoxi.opscairn.jdbc;

import java.io.IOException;
import java.sql.Connection;
import java.sql.PreparedStatement;
import java.sql.ResultSet;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.LinkedHashMap;
import java.util.Map;

/** Bounded pages of an unchanged native ResultSet; fetching never executes SQL. */
final class NativeCursors {
  private final Connection connection;
  private final boolean oracle;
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

  NativeCursors(Connection connection, boolean oracle) {
    this.connection = connection;
    this.oracle = oracle;
  }

  boolean active() {
    return !cursors.isEmpty();
  }

  void execute(Worker.Job job, Worker.Reply reply, String sql, int parameters,
      int timeout, int maxRows, int maxCell, int maxBytes) throws Exception {
    // MariaDB Connector/J buffers an unread streaming result if another query
    // runs on this connection. Do not permit that implicit unbounded read.
    if (cursors.size() >= (oracle ? 32 : 1)) {
      reply.code = "jdbc_busy";
      return;
    }
    Statement statement = parameters == 0
        ? connection.createStatement() : connection.prepareStatement(sql);
    boolean retained = false;
    try {
      statement.setFetchSize(1);
      statement.setQueryTimeout(Math.max(1, (timeout + 999) / 1000));
      if (parameters == 0) statement.setEscapeProcessing(false);
      Worker.bindParameters(job.body, parameters == 0 ? null : (PreparedStatement) statement, parameters);
      if (job.body.available() != 0) throw new IOException("trailing input");
      if (job.cancelled.get()) {
        reply.code = "jdbc_cancelled_not_dispatched";
        return;
      }
      job.statement = statement;
      reply.dispatched = true;
      boolean hasRows = parameters == 0 ? statement.execute(sql) : ((PreparedStatement) statement).execute();
      if (hasRows) {
        Cursor cursor = new Cursor(++nextCursor, statement, statement.getResultSet());
        cursors.put(cursor.id, cursor);
        retained = true;
        read(cursor, reply, maxRows, maxCell, maxBytes);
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
      read(cursor, reply, 100, maxCell, maxBytes);
    } finally {
      job.statement = null;
    }
  }

  private void read(Cursor cursor, Worker.Reply reply, int maxRows, int maxCell, int maxBytes)
      throws Exception {
    if (maxRows == 0) {
      reply.cursor = cursor.id;
      return;
    }
    reply.cursorPage = ++cursor.page;
    try {
      Worker.rows(cursor.rows, reply, maxRows, maxCell, maxBytes, oracle, false);
      if (reply.moreRows) {
        reply.cursor = cursor.id;
        reply.moreRows = false;
      } else {
        close(cursor.id);
      }
    } catch (Exception error) {
      try {
        close(cursor.id);
      } catch (SQLException cleanup) {
        error.addSuppressed(cleanup);
      }
      throw error;
    }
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
