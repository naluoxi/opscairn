package io.github.naluoxi.opscairn.jdbc;

import java.lang.reflect.Proxy;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.Types;
import java.util.concurrent.atomic.AtomicInteger;

/** A page must not evaluate the next row merely to report that more may exist. */
final class NativePageTests {
  static void run() throws Exception {
    AtomicInteger advances = new AtomicInteger();
    ResultSetMetaData metadata = (ResultSetMetaData) Proxy.newProxyInstance(
        NativePageTests.class.getClassLoader(), new Class<?>[] {ResultSetMetaData.class},
        (proxy, method, args) -> {
          switch (method.getName()) {
            case "getColumnCount": return 1;
            case "getColumnLabel": return "ID";
            case "getCatalogName": return "app";
            case "getTableName": return "items";
            case "getColumnName": return "native_id";
            case "getColumnTypeName": return "INTEGER";
            case "getColumnType": return Types.INTEGER;
            default: throw new UnsupportedOperationException(method.getName());
          }
        });
    ResultSet rows = (ResultSet) Proxy.newProxyInstance(
        NativePageTests.class.getClassLoader(), new Class<?>[] {ResultSet.class},
        (proxy, method, args) -> {
          switch (method.getName()) {
            case "getMetaData": return metadata;
            case "next": return advances.incrementAndGet() <= 201;
            case "getString": return String.valueOf(advances.get());
            default: throw new UnsupportedOperationException(method.getName());
          }
        });
    for (int page = 1; page <= 3; page++) {
      Worker.Reply reply = new Worker.Reply();
      Worker.rows(rows, reply, 100, 65536, 2 * 1024 * 1024, false, false);
      String[] column = reply.columns.get(0);
      if (!column[0].equals("ID") || !column[2].equals("app")
          || !column[3].equals("items") || !column[4].equals("native_id")) {
        throw new AssertionError("display label replaced the original source metadata");
      }
      int expected = page < 3 ? 100 : 1;
      if (reply.rows.size() != expected || reply.moreRows != (page < 3)) {
        throw new AssertionError("native result page or EOF was lost");
      }
      if (page < 3 && advances.get() != page * 100) {
        throw new AssertionError("page evaluated an unsolicited lookahead row");
      }
    }
    System.out.println("Native paging passed: bounded pages, no lookahead evaluation, EOF retained");
  }
}
