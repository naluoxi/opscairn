package io.github.naluoxi.opscairn.jdbc;

import java.io.StringReader;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.nio.charset.StandardCharsets;
import java.sql.ResultSet;
import java.sql.ResultSetMetaData;
import java.sql.SQLException;
import java.sql.Types;
import java.util.List;
import java.util.concurrent.atomic.AtomicBoolean;

final class OracleLongTests {
  static void run() throws Exception {
    AtomicBoolean consumed = new AtomicBoolean();
    AtomicBoolean first = new AtomicBoolean(true);
    ResultSetMetaData metadata = (ResultSetMetaData) Proxy.newProxyInstance(
        OracleLongTests.class.getClassLoader(), new Class<?>[] {ResultSetMetaData.class},
        (proxy, method, args) -> {
          switch (method.getName()) {
            case "getColumnCount": return 2;
            case "getColumnLabel": return (int) args[0] == 1 ? "CLOB_FIRST" : "LONG_LAST";
            case "getColumnTypeName": return (int) args[0] == 1 ? "CLOB" : "LONG";
            case "getColumnType": return (int) args[0] == 1 ? Types.CLOB : Types.LONGVARCHAR;
            default: throw new UnsupportedOperationException(method.getName());
          }
        });
    ResultSet rows = (ResultSet) Proxy.newProxyInstance(
        OracleLongTests.class.getClassLoader(), new Class<?>[] {ResultSet.class},
        (proxy, method, args) -> {
          switch (method.getName()) {
            case "getMetaData": return metadata;
            case "next": return first.getAndSet(false);
            case "getCharacterStream":
              if ((int) args[0] == 2) return new StringReader("long value") {
                @Override
                public void close() { consumed.set(true); super.close(); }
              };
              if (!consumed.get()) throw new SQLException("LOB round trip discarded unread LONG", "99999", 17027);
              return new StringReader("lob value");
            default: throw new UnsupportedOperationException(method.getName());
          }
        });
    Constructor<Worker> constructor = Worker.class.getDeclaredConstructor(byte[].class);
    constructor.setAccessible(true);
    Worker worker = constructor.newInstance((Object) new byte[16]);
    Class<?> replyType = Class.forName("io.github.naluoxi.opscairn.jdbc.Worker$Reply");
    Constructor<?> replyConstructor = replyType.getDeclaredConstructor();
    replyConstructor.setAccessible(true);
    Object reply = replyConstructor.newInstance();
    Method collect = Worker.class.getDeclaredMethod("rows", ResultSet.class, replyType, int.class, int.class, int.class, boolean.class, boolean.class);
    collect.setAccessible(true);
    collect.invoke(worker, rows, reply, 4, 1024, 8192, true, true);
    Field resultRows = replyType.getDeclaredField("rows");
    resultRows.setAccessible(true);
    Object[] values = (Object[]) ((List<?>) resultRows.get(reply)).get(0);
    Field data = values[0].getClass().getDeclaredField("data");
    data.setAccessible(true);
    if (!new String((byte[]) data.get(values[0]), StandardCharsets.UTF_8).equals("lob value")
        || !new String((byte[]) data.get(values[1]), StandardCharsets.UTF_8).equals("long value")) {
      throw new AssertionError("Oracle streaming adaptation changed the display column order");
    }
    System.out.println("Oracle LONG/LOB regression passed: inline LONG consumed before LOB; display order preserved");
  }
}
