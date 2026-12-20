package io.github.naluoxi.opscairn.jdbc;

import java.io.ByteArrayInputStream;
import java.io.ByteArrayOutputStream;
import java.io.DataInputStream;
import java.io.DataOutputStream;
import java.lang.reflect.Constructor;
import java.lang.reflect.Field;
import java.lang.reflect.InvocationTargetException;
import java.lang.reflect.Method;
import java.lang.reflect.Proxy;
import java.sql.Connection;
import java.sql.SQLException;
import java.sql.Statement;
import java.util.concurrent.ConcurrentMap;
import java.util.concurrent.atomic.AtomicReference;

/** A connection-wide cancel must be fenced to its actual running operation. */
final class OperationCancellationTests {
  private OperationCancellationTests() {}

  static void run() throws Exception {
    for (boolean fails : new boolean[] {false, true}) {
      AtomicReference<Object> active = new AtomicReference<>();
      AtomicReference<Worker.Job> original = new AtomicReference<>();
      Class<?> managedType = Class.forName(Worker.class.getName() + "$Managed");
      Field fence = managedType.getDeclaredField("activeJob");
      fence.setAccessible(true);
      Statement statement = (Statement) Proxy.newProxyInstance(Worker.class.getClassLoader(),
          new Class<?>[] {Statement.class}, (proxy, method, args) -> {
            if (method.getName().equals("execute")) {
              if (fence.get(active.get()) != original.get()) throw new AssertionError("operation was not activated");
              if (fails) throw new SQLException("statement failed", "22012");
              return false;
            }
            if (method.getName().equals("getLargeUpdateCount")) return 0L;
            return null;
          });
      Connection connection = (Connection) Proxy.newProxyInstance(Worker.class.getClassLoader(),
          new Class<?>[] {Connection.class}, (proxy, method, args) -> statement);
      Constructor<Worker> workerConstructor = Worker.class.getDeclaredConstructor(byte[].class);
      workerConstructor.setAccessible(true);
      Worker worker = workerConstructor.newInstance((Object) new byte[16]);
      Constructor<?> managedConstructor = managedType.getDeclaredConstructor(
          long.class, Connection.class, BridgeSocketFactory.Route.class, boolean.class);
      managedConstructor.setAccessible(true);
      Object managed = managedConstructor.newInstance(1L, connection, null, false);
      active.set(managed);
      Field handles = Worker.class.getDeclaredField("connections");
      handles.setAccessible(true);
      @SuppressWarnings("unchecked")
      ConcurrentMap<Long, Object> connections = (ConcurrentMap<Long, Object>) handles.get(worker);
      connections.put(1L, managed);
      Class<?> headerType = Class.forName(Worker.class.getName() + "$Header");
      Constructor<?> headerConstructor = headerType.getDeclaredConstructor();
      headerConstructor.setAccessible(true);
      Object header = headerConstructor.newInstance();
      for (String name : new String[] {"id", "handle", "revision", "operation"}) {
        Field field = headerType.getDeclaredField(name);
        field.setAccessible(true);
        if (name.equals("operation")) field.setInt(header, 3);
        else field.setLong(header, 1);
      }
      ByteArrayOutputStream bytes = new ByteArrayOutputStream();
      DataOutputStream body = new DataOutputStream(bytes);
      body.writeInt(8);
      body.writeBytes("SELECT 1");
      for (int value : new int[] {1000, 100, 65536, 2 * 1024 * 1024}) body.writeInt(value);
      body.writeBoolean(false);
      body.writeBoolean(false);
      body.writeInt(0);
      Constructor<Worker.Job> jobConstructor = Worker.Job.class.getDeclaredConstructor(headerType, DataInputStream.class);
      jobConstructor.setAccessible(true);
      Worker.Job job = jobConstructor.newInstance(header, new DataInputStream(new ByteArrayInputStream(bytes.toByteArray())));
      original.set(job);
      Method apply = Worker.class.getDeclaredMethod("apply", Worker.Job.class, Worker.Reply.class);
      apply.setAccessible(true);
      try {
        apply.invoke(worker, job, new Worker.Reply());
        if (fails) throw new AssertionError("statement failure lost");
      } catch (InvocationTargetException error) {
        if (!fails || !(error.getCause() instanceof SQLException)) throw error;
      }
      if (fence.get(managed) != null) throw new AssertionError("terminal operation retained cancellation authority");
    }
    System.out.println("Operation cancellation fence passed: active during execution, cleared after success or error");
  }
}
