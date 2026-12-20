package io.github.naluoxi.opscairn.jdbc;

import java.lang.reflect.Method;
import java.sql.Connection;

/** Reads the maintained MariaDB driver's public context; never parses packets or sends SQL. */
final class MySQLSession {
  private final Connection connection;
  private final Method context;
  private final Method serverStatus;
  private final int inTransaction;

  MySQLSession(Connection connection) throws ReflectiveOperationException {
    this.connection = connection;
    ClassLoader loader = connection.getClass().getClassLoader();
    Class<?> driverConnection = Class.forName("org.mariadb.jdbc.Connection", true, loader);
    Class<?> driverContext = Class.forName("org.mariadb.jdbc.client.Context", true, loader);
    Class<?> flags = Class.forName("org.mariadb.jdbc.util.constants.ServerStatus", true, loader);
    context = driverConnection.getMethod("getContext");
    serverStatus = driverContext.getMethod("getServerStatus");
    inTransaction = flags.getField("IN_TRANSACTION").getInt(null);
  }

  String state() throws Exception {
    if (connection.isClosed()) return "";
    int status = ((Number) serverStatus.invoke(context.invoke(connection))).intValue();
    return (status & inTransaction) == 0 ? "IDLE" : "OPEN";
  }
}
