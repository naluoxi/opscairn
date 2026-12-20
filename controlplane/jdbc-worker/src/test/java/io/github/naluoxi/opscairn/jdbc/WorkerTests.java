package io.github.naluoxi.opscairn.jdbc;

import java.lang.reflect.*;
import java.sql.Connection;
import java.sql.SQLException;
import java.util.concurrent.ConcurrentMap;
import java.util.concurrent.Semaphore;
import java.util.concurrent.atomic.AtomicBoolean;
import java.util.concurrent.atomic.AtomicInteger;

/** Ordinary application lifecycle tests; no database, sockets or driver source. */
public final class WorkerTests {
  public static void main(String[] arguments) throws Exception {
    BridgeSocketFactoryTests.run();
    OracleLongTests.run();
    NativePageTests.run();
    CursorProtocolTests.run();
    OperationCancellationTests.run();
    for (boolean closeFails : new boolean[] {false, true}) {
      Constructor<Worker> constructor = Worker.class.getDeclaredConstructor(byte[].class);
      constructor.setAccessible(true);
      Worker worker = constructor.newInstance((Object) new byte[16]);
      AtomicInteger closes = new AtomicInteger();
      Connection connection =
          (Connection)
              Proxy.newProxyInstance(
                  WorkerTests.class.getClassLoader(),
                  new Class<?>[] {Connection.class},
                  (proxy, method, values) -> {
                    if (method.getName().equals("rollback"))
                      throw new SQLException("rollback failed", "08006");
                    if (method.getName().equals("close")) {
                      if (worker.idle()) throw new AssertionError("idle before physical close returned");
                      closes.incrementAndGet();
                      if (closeFails) throw new SQLException("close unconfirmed", "08006");
                      return null;
                    }
                    throw new UnsupportedOperationException(method.getName());
                  });
      Class<?> type = Class.forName("io.github.naluoxi.opscairn.jdbc.Worker$Managed");
      Constructor<?> managedConstructor = type.getDeclaredConstructor(long.class, Connection.class, BridgeSocketFactory.Route.class, boolean.class);
      managedConstructor.setAccessible(true);
      Object managed = managedConstructor.newInstance(1L, connection, null, false);
      Field manual = type.getDeclaredField("manual");
      manual.setAccessible(true);
      manual.setBoolean(managed, true);
      Field connections = Worker.class.getDeclaredField("connections");
      connections.setAccessible(true);
      @SuppressWarnings("unchecked")
      ConcurrentMap<Long, Object> handles = (ConcurrentMap<Long, Object>) connections.get(worker);
      handles.put(1L, managed);
      if (worker.idle()) throw new AssertionError("open handle reported idle");
      Field slots = Worker.class.getDeclaredField("connectionSlots");
      slots.setAccessible(true);
      Semaphore quota = (Semaphore) slots.get(worker);
      quota.acquire();
      Method close = Worker.class.getDeclaredMethod("closePhysical", type, boolean.class);
      close.setAccessible(true);
      try {
        close.invoke(worker, managed, true);
        throw new AssertionError("rollback failure was hidden");
      } catch (InvocationTargetException expected) {
        if (!(expected.getCause() instanceof SQLException)) throw expected;
      }
      if (closes.get() != 1) throw new AssertionError("rollback failure skipped close");
      Field released = type.getDeclaredField("released");
      released.setAccessible(true);
      boolean wasReleased = ((AtomicBoolean) released.get(managed)).get();
      if (wasReleased == closeFails || handles.containsKey(1L) != closeFails) {
        throw new AssertionError("unconfirmed close discarded cleanup reference");
      }
      if (worker.idle() == closeFails) throw new AssertionError("wrong idle state after close");
      if (quota.availablePermits() != (closeFails ? 31 : 32))
        throw new AssertionError("slot accounting");
    }
    System.out.println(
        "Worker cleanup tests passed: rollback failure still closes; unconfirmed close retains"
            + " handle");
  }
}
