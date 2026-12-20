package io.github.naluoxi.opscairn.jdbc;

import java.io.*;
import java.nio.ByteBuffer;
import java.nio.charset.CharacterCodingException;
import java.nio.charset.CodingErrorAction;
import java.nio.charset.StandardCharsets;
import java.sql.*;
import java.util.*;
import java.util.concurrent.*;
import java.util.concurrent.atomic.*;
import java.util.concurrent.locks.ReentrantLock;

/** Local, backend-owned JDBC protocol. No network listener or business ACL. */
public final class Worker {
  private static final int VERSION = 7;
  private static final int MAGIC = 0x4f434a57;
  private static final int MAX_REQUEST = 4 * 1024 * 1024;
  private static final int MAX_RESPONSE = 2 * 1024 * 1024;
  private static final int MAX_CELL = 65536;
  private static final int MAX_ROWS = 500;
  private static final int MAX_RESULT = 2 * 1024 * 1024;
  private static final int READY = 1, OPEN = 2, EXECUTE = 3, BEGIN = 4;
  private static final int COMMIT = 5, ROLLBACK = 6, CLOSE = 7, CANCEL = 8, ABORT = 9, RETIRE = 10;
  private static final int LOAD = 11;
  private static final int FETCH = 12, CLOSE_CURSOR = 13, IDLE = 14;
  private final Drivers drivers = new Drivers();
  private final byte[] generation;
  private final DataInputStream input = new DataInputStream(System.in);
  private final DataOutputStream output = new DataOutputStream(System.out);
  private final ConcurrentMap<Long, Managed> connections = new ConcurrentHashMap<>();
  private final ConcurrentMap<Long, Job> jobs = new ConcurrentHashMap<>();
  private final Semaphore connectionSlots = new Semaphore(32);
  private final AtomicLong handles = new AtomicLong();
  private final ThreadPoolExecutor execution = executor(4, 4);
  private final ThreadPoolExecutor controls = executor(2, 4);

  private static ThreadPoolExecutor executor(int size, int queue) {
    return new ThreadPoolExecutor(
        size,
        size,
        0,
        TimeUnit.SECONDS,
        new ArrayBlockingQueue<>(queue),
        runnable -> {
          Thread thread = new Thread(runnable, "opscairn-jdbc");
          thread.setDaemon(true);
          return thread;
        },
        new ThreadPoolExecutor.AbortPolicy());
  }

  private Worker(byte[] generation) {
    this.generation = generation;
  }

  private static final class Header {
    long id, handle, revision;
    int operation;
  }

  private static final class Managed {
    final long handle;
    final Connection connection;
    final BridgeSocketFactory.Route route;
    final boolean oracle;
    PostgresSession postgres;
    MySQLSession mysql;
    NativeCursors cursors;
    final AtomicBoolean released = new AtomicBoolean();
    volatile boolean lost, manual;
    final ReentrantLock lock = new ReentrantLock();
    final Object cancellation = new Object();
    Job activeJob;
    long revision = 1;
    long lastRequest;

    Managed(long handle, Connection connection, BridgeSocketFactory.Route route, boolean oracle) {
      this.handle = handle;
      this.connection = connection;
      this.route = route;
      this.oracle = oracle;
    }
  }

  static final class Job {
    final Header header;
    final DataInputStream body;
    final long originalHandle, originalRevision;
    final AtomicBoolean cancelled = new AtomicBoolean();
    volatile Statement statement;
    volatile Managed managed;

    Job(Header header, DataInputStream body) {
      this.header = header;
      this.body = body;
      this.originalHandle = header.handle;
      this.originalRevision = header.revision;
    }
  }

  static final class Cell {
    int kind;
    boolean truncated, readError;
    byte[] data = new byte[0];
  }

  static final class Reply {
    String code = "ok", state = "", message = "";
    boolean known = true, dispatched, manual, moreRows;
    int vendor;
    int budget = MAX_RESULT - 512;
    long affected = -1;
    long cursor, cursorPage;
    String transactionState = "";
    String severity = "", detail = "", hint = "";
    int position;
    final List<String[]> columns = new ArrayList<>();
    final List<Cell[]> rows = new ArrayList<>();
  }

  private static byte[] data(DataInputStream input, int limit) throws IOException {
    int length = input.readInt();
    if (length < 0 || length > limit || length > input.available())
      throw new IOException("invalid field");
    byte[] bytes = new byte[length];
    input.readFully(bytes);
    return bytes;
  }

  static String text(DataInputStream input, int limit) throws IOException {
    byte[] bytes = data(input, limit);
    try {
      return StandardCharsets.UTF_8
          .newDecoder()
          .onMalformedInput(CodingErrorAction.REPORT)
          .onUnmappableCharacter(CodingErrorAction.REPORT)
          .decode(ByteBuffer.wrap(bytes))
          .toString();
    } catch (CharacterCodingException error) {
      throw new IOException("invalid UTF8");
    }
  }

  private static void writeData(DataOutputStream output, byte[] value) throws IOException {
    output.writeInt(value.length);
    output.write(value);
  }

  private static void writeText(DataOutputStream output, String value) throws IOException {
    writeData(output, value.getBytes(StandardCharsets.UTF_8));
  }

  private void header(DataOutputStream target, Header header) throws IOException {
    target.writeInt(MAGIC);
    target.writeShort(VERSION);
    target.write(generation);
    target.writeLong(header.id);
    target.writeByte(header.operation);
    target.writeLong(header.handle);
    target.writeLong(header.revision);
  }

  private void frame(byte[] bytes) throws IOException {
    if (bytes.length > MAX_RESPONSE) throw new IOException("reply limit");
    // No interleaved frames. At most four bounded data replies and two
    // small control replies can block on a slow reader.
    synchronized (output) {
      output.writeInt(bytes.length);
      output.write(bytes);
      output.flush();
    }
  }

  private void reply(Header header, Reply reply) throws IOException {
    ByteArrayOutputStream bytes = new ByteArrayOutputStream();
    DataOutputStream target = new DataOutputStream(bytes);
    header(target, header);
    writeText(target, reply.code);
    target.writeBoolean(reply.known);
    target.writeBoolean(reply.dispatched);
    target.writeBoolean(reply.manual);
    target.writeBoolean(reply.moreRows);
    target.writeInt(reply.vendor);
    writeText(target, reply.state);
    writeText(target, reply.message);
    writeText(target, reply.severity);
    writeText(target, reply.detail);
    writeText(target, reply.hint);
    target.writeInt(reply.position);
    target.writeLong(reply.affected);
    target.writeLong(reply.cursor);
    target.writeLong(reply.cursorPage);
    writeText(target, reply.transactionState);
    target.writeInt(reply.columns.size());
    for (String[] column : reply.columns) {
      writeText(target, column[0]);
      writeText(target, column[1]);
      for (int i = 2; i < 5; i++) writeText(target, column.length > i ? column[i] : "");
    }
    target.writeInt(reply.rows.size());
    for (Cell[] row : reply.rows) {
      for (Cell cell : row) {
        target.writeByte(cell.kind);
        target.writeBoolean(cell.truncated);
        target.writeBoolean(cell.readError);
        writeData(target, cell.data);
      }
    }
    frame(bytes.toByteArray());
  }

  private void release(Managed managed) {
    managed.lost = true;
    if (managed.route != null) managed.route.close();
    connections.remove(managed.handle, managed);
    if (managed.released.compareAndSet(false, true)) connectionSlots.release();
  }

  private void closePhysical(Managed managed, boolean rollback) throws SQLException {
    managed.lost = true;
    SQLException failure = null;
    if (managed.postgres != null) {
      try {
        managed.postgres.close(0);
      } catch (SQLException error) {
        failure = error;
      }
    }
    if (managed.cursors != null) {
      try {
        managed.cursors.close(0);
      } catch (SQLException error) {
        if (failure == null) failure = error;
        else failure.addSuppressed(error);
      }
    }
    if (rollback && managed.manual) {
      try {
        managed.connection.rollback();
      } catch (SQLException error) {
        if (failure == null) failure = error;
        else failure.addSuppressed(error);
      }
    }
    boolean closed = false;
    try {
      managed.connection.close();
      closed = true;
    } catch (SQLException error) {
      if (failure == null) failure = error;
      else failure.addSuppressed(error);
    }
    // If close itself is unconfirmed, retain the lost handle and slot so it
    // stays reachable for cleanup. A rollback error alone cannot skip close.
    if (closed) release(managed);
    if (failure != null) throw failure;
  }

  private void control(Job control) throws Exception {
    long target = control.body.readLong();
    if (control.body.available() != 0) throw new IOException("invalid cancel");
    if (control.header.operation == RETIRE) {
      Managed managed = connections.get(control.header.handle);
      Reply result = new Reply();
      result.code = "jdbc_cancel_finished";
      if (managed != null) {
        if (!managed.lock.tryLock()) {
          result.code = "jdbc_conflict";
        } else {
          try {
            if (managed.revision != control.header.revision || managed.lastRequest != target) {
              result.code = "jdbc_conflict";
            } else {
              result.dispatched = true;
              closePhysical(managed, true);
            }
          } finally {
            managed.lock.unlock();
          }
        }
      }
      reply(control.header, result);
      return;
    }
    Job job = jobs.get(target);
    Reply result = new Reply();
    result.code = "jdbc_cancel_finished";
    if (job != null
        && job.originalHandle == control.header.handle
        && job.originalRevision == control.header.revision) {
      job.cancelled.set(true);
      result.code = "jdbc_cancel_requested";
      if ((control.header.operation == ABORT || job.header.operation == OPEN)
          && job.managed != null) {
        Managed managed = job.managed;
        managed.lost = true;
        // Public JDBC connection abort, scoped to this connection.
        // Never kill a shared JVM as ordinary request cancellation.
        managed.connection.abort(Runnable::run);
        release(managed);
      } else if (job.managed != null && job.managed.postgres != null) {
        Managed managed = job.managed;
        // PG cancellation addresses a connection, rather than a Statement.
        // Fence terminal/start transitions so a late cancellation cannot
        // reach a later operation on this same physical connection.
        synchronized (managed.cancellation) {
          if (managed.activeJob == job) managed.postgres.cancel();
        }
      } else if (job.statement != null) {
        job.statement.cancel();
      }
    }
    reply(control.header, result);
  }

  private static boolean plainName(String name) {
    return name.length() > 0 && name.length() <= 255 && name.matches("[A-Za-z0-9_.:-]+");
  }

  private void open(Job job, Reply result) throws Exception {
    DataInputStream body = job.body;
    String engine = text(body, 32);
    String host = text(body, 255);
    int port = Integer.parseInt(text(body, 5));
    String service = text(body, 255);
    String username = text(body, 256);
    String password = text(body, 4096);
    String tlsMode = text(body, 32);
    int bridgePort = body.readInt();
    String bridgeToken = text(body, 64);
    if (body.available() != 0
        || !(engine.equals("oracle")
            || engine.equals("postgres")
            || engine.equals("mysql")
            || engine.equals("mariadb"))
        || !plainName(host)
        || !plainName(service)
        || port < 1
        || port > 65535
        || username.isEmpty()
        || !(tlsMode.equals("disable")
            || tlsMode.equals("require")
            || tlsMode.equals("verify-full"))
        || bridgePort != 0 && !(engine.equals("mysql") || engine.equals("mariadb") || engine.equals("oracle") || engine.equals("postgres"))
        || bridgePort == 0 && !bridgeToken.isEmpty()
        || bridgePort != 0 && (bridgePort < 1 || bridgePort > 65535 || !bridgeToken.matches("[a-f0-9]{64}"))) {
      throw new IOException("invalid open");
    }
    if (!connectionSlots.tryAcquire()) {
      result.code = "jdbc_busy";
      return;
    }
    Connection connection = null;
    BridgeSocketFactory.Route route = null;
    boolean installed = false;
    try {
      Properties properties = new Properties();
      properties.setProperty("user", username);
      properties.setProperty("password", password);
      if (bridgePort != 0) {
        route = BridgeSocketFactory.register(host, bridgePort, bridgeToken, engine.equals("oracle"));
        if (engine.equals("oracle")) {
          properties.setProperty("oracle.net.socksProxyHost", "127.0.0.1");
          properties.setProperty("oracle.net.socksProxyPort", Integer.toString(bridgePort));
          properties.setProperty("oracle.net.socksRemoteDNS", "true");
        } else {
          properties.setProperty("socketFactory", BridgeSocketFactory.class.getName());
          // Cancellation must retain the logical hostname and virtual port,
          // rather than using the bridge socket's physical loopback IP.
          properties.setProperty("useIpForKillQuery", "false");
        }
      }
      int logicalPort = bridgePort == 0 || engine.equals("oracle") ? port : bridgePort;
      DriverTarget target = driverTarget(engine, host, logicalPort, service, tlsMode, properties);
      Driver driver = drivers.get(engine);
      if (driver == null) {
        result.code = "jdbc_driver_missing";
        properties.clear();
        return;
      }
      result.dispatched = true;
      try {
        connection = engine.equals("oracle")
            ? OracleConnections.open(driver, target.url, properties, tlsMode)
            : driver.connect(target.url, properties);
      } finally {
        properties.clear();
      }
      if (connection == null) throw new SQLException("Driver unavailable", "08001");
      long handle = handles.incrementAndGet();
      Managed managed = new Managed(handle, connection, route, engine.equals("oracle"));
      if (engine.equals("postgres")) managed.postgres = new PostgresSession(connection);
      else managed.cursors = new NativeCursors(connection, managed.oracle);
      if (engine.equals("mysql") || engine.equals("mariadb")) managed.mysql = new MySQLSession(connection);
      managed.lastRequest = job.header.id;
      job.managed = managed;
      connections.put(handle, managed);
      job.header.handle = handle;
      job.header.revision = managed.revision;
      installed = true;
      if (job.cancelled.get()) {
        closePhysical(managed, false);
        result.code = "jdbc_cancelled";
      }
    } finally {
      if (!installed) {
        try {
          if (connection != null) connection.close();
        } finally {
          if (route != null) route.close();
          connectionSlots.release();
        }
      }
    }
  }

  private static final class DriverTarget {
    final String driverClass;
    final String url;

    DriverTarget(String driverClass, String url) {
      this.driverClass = driverClass;
      this.url = url;
    }
  }

  // The logical hostname remains the TLS peer identity. Authorized MySQL
  // connections use a session-local virtual port understood by our factory;
  // the Go bridge alone knows and dials the saved physical destination.
  private static DriverTarget driverTarget(
      String engine,
      String host,
      int port,
      String database,
      String tlsMode,
      Properties properties) {
    if (engine.equals("oracle")) {
      properties.setProperty("oracle.net.CONNECT_TIMEOUT", "5000");
      properties.setProperty("oracle.jdbc.ReadTimeout", "30000");
      properties.setProperty("oracle.jdbc.defaultLobPrefetchSize", "-1");
      properties.setProperty("defaultRowPrefetch", "1");
      properties.setProperty("oracle.net.disableOob", "true");
      properties.setProperty("oracle.net.ssl_server_dn_match", tlsMode.equals("verify-full") ? "true" : "false");
      return new DriverTarget(
          "oracle.jdbc.OracleDriver",
          "jdbc:oracle:thin:@(DESCRIPTION=(RETRY_COUNT=0)(ADDRESS=(PROTOCOL="
              + (tlsMode.equals("disable") ? "TCP" : "TCPS")
              + ")(HOST="
              + host
              + ")(PORT="
              + port
              + "))(CONNECT_DATA=(SERVER=DEDICATED)(SERVICE_NAME="
              + database
              + ")))");
    }
    String address = host.indexOf(':') >= 0 ? "[" + host + "]" : host;
    if (engine.equals("postgres")) {
      properties.setProperty("connectTimeout", "5");
      properties.setProperty("socketTimeout", "30");
      properties.setProperty("sslmode", tlsMode);
      properties.setProperty("autosave", "never");
      properties.setProperty("gssEncMode", "disable");
      properties.setProperty("binaryTransfer", "false");
      properties.setProperty("prepareThreshold", "0");
      if (!tlsMode.equals("disable")) {
        properties.setProperty("sslfactory", tlsMode.equals("require")
            ? "org.postgresql.ssl.NonValidatingFactory" : "org.postgresql.ssl.DefaultJavaSSLFactory");
      }
      properties.setProperty("logServerErrorDetail", "false");
      return new DriverTarget(
          "org.postgresql.Driver", "jdbc:postgresql://" + address + ":" + port + "/" + database);
    }
    properties.setProperty("connectTimeout", "5000");
    properties.setProperty("socketTimeout", "30000");
    properties.setProperty("sslMode", tlsMode.equals("require") ? "trust" : tlsMode);
    properties.setProperty("autoReconnect", "false");
    properties.setProperty("transactionReplay", "false");
    properties.setProperty("permitRedirect", "false");
    properties.setProperty("allowMultiQueries", "false");
    properties.setProperty("allowLocalInfile", "false");
    properties.setProperty("useServerPrepStmts", "true");
    return new DriverTarget(
        "org.mariadb.jdbc.Driver", "jdbc:mariadb://" + address + ":" + port + "/" + database);
  }

  private static void utf8(ByteArrayOutputStream output, int codePoint) {
    if (codePoint < 0x80) output.write(codePoint);
    else if (codePoint < 0x800) {
      output.write(0xc0 | (codePoint >> 6));
      output.write(0x80 | (codePoint & 63));
    } else if (codePoint < 0x10000) {
      output.write(0xe0 | (codePoint >> 12));
      output.write(0x80 | ((codePoint >> 6) & 63));
      output.write(0x80 | (codePoint & 63));
    } else {
      output.write(0xf0 | (codePoint >> 18));
      output.write(0x80 | ((codePoint >> 12) & 63));
      output.write(0x80 | ((codePoint >> 6) & 63));
      output.write(0x80 | (codePoint & 63));
    }
  }

  static Cell characters(Reader source, int limit) {
    Cell cell = new Cell();
    if (source == null) return cell;
    cell.kind = 1;
    ByteArrayOutputStream output = new ByteArrayOutputStream(Math.min(limit, 8192));
    // BufferedReader carries UTF16 pairs across its own chunk boundaries.
    // The byte cap is checked before emitting a complete UTF8 code point.
    try (Reader reader = new BufferedReader(source, 8192)) {
      while (true) {
        int first = reader.read();
        if (first < 0) break;
        int codePoint = first;
        if (Character.isHighSurrogate((char) first)) {
          int second = reader.read();
          if (second < 0 || !Character.isLowSurrogate((char) second))
            throw new IOException("invalid UTF16");
          codePoint = Character.toCodePoint((char) first, (char) second);
        } else if (Character.isLowSurrogate((char) first)) throw new IOException("invalid UTF16");
        int size = codePoint < 0x80 ? 1 : codePoint < 0x800 ? 2 : codePoint < 0x10000 ? 3 : 4;
        if (output.size() + size > limit) {
          cell.truncated = true;
          break;
        }
        utf8(output, codePoint);
      }
    } catch (IOException error) {
      cell.readError = true;
    }
    cell.data = output.toByteArray();
    return cell;
  }

  private static Cell binary(InputStream source, int limit) {
    Cell cell = new Cell();
    if (source == null) return cell;
    cell.kind = 2;
    ByteArrayOutputStream output = new ByteArrayOutputStream(Math.min(limit, 8192));
    try (InputStream input = source) {
      byte[] buffer = new byte[8192];
      while (true) {
        int count = input.read(buffer, 0, Math.min(buffer.length, limit - output.size() + 1));
        if (count < 0) break;
        int retained = Math.min(count, limit - output.size());
        output.write(buffer, 0, retained);
        if (count > retained) {
          cell.truncated = true;
          break;
        }
      }
    } catch (IOException error) {
      cell.readError = true;
    }
    cell.data = output.toByteArray();
    return cell;
  }

  private static boolean binaryType(int type) {
    return type == Types.BINARY
        || type == Types.VARBINARY
        || type == Types.LONGVARBINARY
        || type == Types.BLOB;
  }

  private static Cell cell(ResultSet rows, int column, int type, int limit) throws SQLException {
    if (binaryType(type)) return binary(rows.getBinaryStream(column), limit);
    switch (type) {
      case Types.VARCHAR:
      case Types.NVARCHAR:
      case Types.CHAR:
      case Types.NCHAR:
      case Types.LONGVARCHAR:
      case Types.LONGNVARCHAR:
      case Types.CLOB:
      case Types.NCLOB:
        return characters(rows.getCharacterStream(column), limit);
      case Types.NUMERIC:
      case Types.DECIMAL:
      case Types.INTEGER:
      case Types.SMALLINT:
      case Types.TINYINT:
      case Types.BIGINT:
      case Types.FLOAT:
      case Types.DOUBLE:
      case Types.REAL:
      case Types.DATE:
      case Types.TIME:
      case Types.TIMESTAMP:
      case Types.TIMESTAMP_WITH_TIMEZONE:
      case Types.TIME_WITH_TIMEZONE:
      case Types.BOOLEAN:
      case Types.BIT:
        String scalar = rows.getString(column);
        return characters(scalar == null ? null : new StringReader(scalar), limit);
      default:
        // Unknown object types are not converted with getString/getObject:
        // those APIs could materialize an unchecked entire large value.
        throw new SQLException("Unsupported JDBC result type", "0A000");
    }
  }

  static void rows(ResultSet rows, Reply result, int maxRows, int maxCell, int maxBytes, boolean oracle, boolean lookahead)
      throws Exception {
    ResultSetMetaData metadata = rows.getMetaData();
    int columns = metadata.getColumnCount();
    if (columns < 1 || columns > 4096) throw new SQLException("Column limit", "54000");
    result.budget = maxBytes - 512;
    int[] types = new int[columns];
    for (int i = 1; i <= columns; i++) {
      String name = metadata.getColumnLabel(i);
      String type = metadata.getColumnTypeName(i);
      String schema = oracle ? "" : metadata.getCatalogName(i);
      String table = oracle ? "" : metadata.getTableName(i);
      String source = oracle ? "" : metadata.getColumnName(i);
      schema = schema == null ? "" : schema;
      table = table == null ? "" : table;
      source = source == null ? "" : source;
      int names = name.getBytes(StandardCharsets.UTF_8).length;
      int typeBytes = type.getBytes(StandardCharsets.UTF_8).length;
      int schemaBytes = schema.getBytes(StandardCharsets.UTF_8).length;
      int tableBytes = table.getBytes(StandardCharsets.UTF_8).length;
      int sourceBytes = source.getBytes(StandardCharsets.UTF_8).length;
      if (names > 1024 || typeBytes > 256 || schemaBytes > 1024 || tableBytes > 1024 || sourceBytes > 1024)
        throw new SQLException("Metadata limit", "54000");
      int charge = 6 * (names + typeBytes + schemaBytes + tableBytes + sourceBytes) + 128;
      if (result.budget < charge) throw new SQLException("Metadata budget", "54000");
      result.budget -= charge;
      result.columns.add(new String[] {name, type, schema, table, source});
      types[i - 1] = metadata.getColumnType(i);
    }
    // Oracle LONG values are inline streams. A LOB locator read can perform
    // another JDBC round trip and discard a later, unread LONG. Consume LONGs
    // in their original relative order first, then read the other columns;
    // values remain stored at their original display indexes.
    int[] order = new int[columns];
    int next = 0;
    if (oracle) {
      for (int i = 0; i < columns; i++) if (longType(types[i])) order[next++] = i;
    }
    for (int i = 0; i < columns; i++) {
      if (!oracle || !longType(types[i])) order[next++] = i;
    }
    if (result.budget < columns * 64) throw new SQLException("Result limit", "54000");
    while (result.rows.size() < maxRows && result.budget >= columns * 64) {
      if (!rows.next()) return;
      result.budget -= columns * 64;
      Cell[] values = new Cell[columns];
      for (int i : order) {
        int multiplier = binaryType(types[i]) ? 2 : 6;
        int allowed = Math.min(maxCell, Math.max(0, result.budget / multiplier));
        values[i] = cell(rows, i + 1, types[i], allowed);
        result.budget -= values[i].data.length * multiplier;
        if (values[i].readError) {
          for (int j = 0; j < columns; j++) {
            if (values[j] == null) {
              values[j] = new Cell();
              values[j].readError = true;
            }
          }
          result.rows.add(values);
          throw new IOException("value read failed");
        }
      }
      result.rows.add(values);
    }
    result.moreRows = !lookahead || rows.next();
  }

  private static boolean longType(int type) {
    return type == Types.LONGVARCHAR || type == Types.LONGNVARCHAR || type == Types.LONGVARBINARY;
  }

  private void execute(Job job, Managed managed, Reply result) throws Exception {
    String sql = text(job.body, 65536);
    int timeout = job.body.readInt();
    int maxRows = job.body.readInt(), maxCell = job.body.readInt(), maxBytes = job.body.readInt();
    boolean pageable = job.body.readBoolean();
    boolean analyzed = job.body.readBoolean();
    int parameters = job.body.readInt();
    if (sql.trim().isEmpty()
        || sql.indexOf(0) >= 0
        || timeout < 1
        || timeout > 30000
        || maxRows < (pageable ? 0 : 1)
        || maxRows > MAX_ROWS
        || pageable && maxRows > 100
        || maxCell < 1
        || maxCell > MAX_CELL
        || maxBytes < 1024
        || maxBytes > MAX_RESULT
        || parameters < 0
        || parameters > 64) {
      throw new IOException("invalid execution");
    }
    if (managed.postgres != null) {
      managed.postgres.execute(job, result, sql, parameters, timeout, maxRows, maxCell, maxBytes, analyzed, pageable);
      return;
    }
    if (analyzed) throw new IOException("PG operation unavailable");
    if (managed.mysql != null && managed.cursors.active()) {
      result.code = "jdbc_busy";
      return;
    }
    if (pageable) {
      managed.cursors.execute(job, result, sql, parameters, timeout, maxRows, maxCell, maxBytes);
      return;
    }
    result.budget = maxBytes - 512;
    try (Statement statement =
        parameters == 0
            ? managed.connection.createStatement()
            : managed.connection.prepareStatement(sql)) {
      job.statement = statement;
      statement.setQueryTimeout(Math.max(1, (timeout + 999) / 1000));
      statement.setFetchSize(1);
      if (parameters == 0) statement.setEscapeProcessing(false);
      PreparedStatement bound = parameters == 0 ? null : (PreparedStatement) statement;
      bindParameters(job.body, bound, parameters);
      if (job.body.available() != 0) throw new IOException("trailing input");
      if (job.cancelled.get()) {
        result.code = "jdbc_cancelled_not_dispatched";
        return;
      }
      result.dispatched = true;
      if (parameters == 0 ? statement.execute(sql) : bound.execute()) {
        try (ResultSet rows = statement.getResultSet()) {
          rows(rows, result, maxRows, maxCell, maxBytes, managed.oracle, true);
        }
      } else result.affected = statement.getLargeUpdateCount();
    } finally {
      job.statement = null;
    }
  }

  static void bindParameters(DataInputStream body, PreparedStatement bound, int parameters) throws Exception {
    for (int i = 1; i <= parameters; i++) {
      int kind = body.readUnsignedByte();
      switch (kind) {
        case 0:
          bound.setNull(i, Types.NULL);
          break;
        case 1:
          bound.setString(i, text(body, MAX_REQUEST));
          break;
        case 2:
          bound.setBytes(i, data(body, MAX_REQUEST));
          break;
        case 3:
          bound.setLong(i, body.readLong());
          break;
        case 4:
          String value = text(body, MAX_REQUEST);
          bound.setCharacterStream(i, new StringReader(value), value.length());
          break;
        case 5:
          byte[] bytes = data(body, MAX_REQUEST);
          bound.setBinaryStream(i, new ByteArrayInputStream(bytes), bytes.length);
          break;
        default:
          throw new IOException("invalid parameter");
      }
    }
  }

  private void apply(Job job, Reply result) throws Exception {
    Managed managed = connections.get(job.header.handle);
    if (managed == null) {
      result.code = "jdbc_conflict";
      return;
    }
    job.managed = managed;
    managed.lock.lock();
    try {
      if (managed.lost || managed.revision != job.header.revision) {
        result.code = "jdbc_conflict";
        job.header.revision = managed.revision;
        result.manual = managed.manual;
        return;
      }
      if (job.header.operation != EXECUTE && job.header.operation != FETCH
          && job.header.operation != CLOSE_CURSOR && job.body.available() != 0)
        throw new IOException("invalid lifecycle");
      managed.lastRequest = job.header.id;
      synchronized (managed.cancellation) {
        managed.activeJob = job;
      }
      try {
        switch (job.header.operation) {
          case EXECUTE:
            execute(job, managed, result);
            break;
          case BEGIN:
            if (managed.manual) {
              result.code = "jdbc_conflict";
              return;
            }
            result.dispatched = true;
            if (managed.postgres != null) managed.postgres.begin();
            else managed.connection.setAutoCommit(false);
            managed.manual = true;
            break;
          case COMMIT:
          case ROLLBACK:
            if (!managed.manual) {
              result.code = "jdbc_conflict";
              return;
            }
            result.dispatched = true;
            if (managed.cursors != null) managed.cursors.close(0);
            if (managed.postgres != null) {
              managed.postgres.close(0);
              if (job.header.operation == COMMIT && !managed.postgres.state().equals("OPEN")) {
                result.code = "jdbc_conflict";
                result.dispatched = false;
                return;
              }
            }
            if (job.header.operation == COMMIT) managed.connection.commit();
            else managed.connection.rollback();
            managed.connection.setAutoCommit(true);
            managed.manual = false;
            break;
          case FETCH:
            if (job.body.available() != 16) throw new IOException("invalid fetch");
            if (job.cancelled.get()) {
              result.code = "jdbc_cancelled_not_dispatched";
              break;
            }
            if (managed.postgres != null)
              managed.postgres.fetch(job, result, job.body.readLong(), job.body.readLong(), MAX_CELL, MAX_RESULT);
            else managed.cursors.fetch(job, result, job.body.readLong(), job.body.readLong(), MAX_CELL, MAX_RESULT);
            break;
          case CLOSE_CURSOR:
            if (job.body.available() != 8) throw new IOException("invalid cursor close");
            if (managed.postgres != null) managed.postgres.close(job.body.readLong());
            else managed.cursors.close(job.body.readLong());
            result.dispatched = true;
            break;
          case CLOSE:
            result.dispatched = true;
            closePhysical(managed, true);
            break;
          default:
            throw new IOException("unknown operation");
        }
      } finally {
        synchronized (managed.cancellation) {
          managed.activeJob = null;
        }
        managed.revision++;
        job.header.revision = managed.revision;
        result.manual = managed.manual;
        if (managed.postgres != null && !managed.lost) result.transactionState = managed.postgres.state();
        if (managed.mysql != null && !managed.lost) result.transactionState = managed.mysql.state();
      }
    } finally {
      managed.lock.unlock();
    }
  }

  private void run(Job job) {
    Reply result = new Reply();
    try {
      if (job.header.operation == LOAD) {
        if (job.header.handle != 0 || job.header.revision != 0)
          throw new IOException("invalid driver handle");
        result.code = drivers.load(job.body);
      } else if (job.header.operation == OPEN) open(job, result);
      else apply(job, result);
    } catch (SQLException error) {
      // ERR packets do not carry a fresh server status. In particular, a
      // deadlock may already have rolled back the transaction. Never report
      // the driver's preceding successful status as this failed SQL's state.
      if (job.managed != null && job.managed.mysql != null) result.transactionState = "";
      result.code = "jdbc_sql_error";
      result.vendor = error.getErrorCode();
      result.state = error.getSQLState() == null ? "" : error.getSQLState();
      if (job.header.operation != OPEN) {
        result.message =
            new String(
                characters(
                        new StringReader(error.getMessage() == null ? "" : error.getMessage()),
                        Math.min(MAX_CELL, Math.max(0, result.budget / 6)))
                    .data,
                StandardCharsets.UTF_8);
      }
      if (job.managed != null && job.managed.postgres != null) {
        try {
          job.managed.postgres.diagnostic(error, result);
        } catch (Exception ignored) {
          // Keep the original bounded JDBC diagnostic if optional detail is unavailable.
        }
      }
      boolean lost =
          result.state.startsWith("08")
              || error instanceof SQLRecoverableException
              || error instanceof SQLNonTransientConnectionException
              || error instanceof SQLTransientConnectionException
              || job.header.operation == COMMIT
              || job.header.operation == ROLLBACK
              || job.header.operation == CLOSE;
      if (lost) {
        result.code = "jdbc_connection_lost";
        result.known = false;
        if (job.managed != null) {
          try {
            closePhysical(job.managed, false);
          } catch (SQLException ignored) {
          }
        }
      }
    } catch (Exception error) {
      if (job.managed != null && job.managed.mysql != null) result.transactionState = "";
      result.code = "jdbc_value_read_error";
      result.known = false;
      if (job.managed != null) {
        try {
          closePhysical(job.managed, false);
        } catch (SQLException ignored) {
        }
      }
    } finally {
      jobs.remove(job.header.id, job);
    }
    try {
      reply(job.header, result);
    } catch (IOException error) {
      System.exit(2);
    }
  }

  // An unconfirmed physical close retains its handle and prevents idle shutdown.
  boolean idle() {
    return connections.isEmpty() && jobs.isEmpty();
  }

  private void serve() throws Exception {
    Header ready = new Header();
    ready.operation = READY;
    ByteArrayOutputStream bytes = new ByteArrayOutputStream();
    DataOutputStream message = new DataOutputStream(bytes);
    header(message, ready);
    writeText(message, System.getProperty("java.version"));
    writeText(message, System.getProperty("os.arch"));
    message.writeInt(MAX_ROWS);
    message.writeInt(MAX_CELL);
    message.writeInt(MAX_RESULT);
    message.writeInt(MAX_REQUEST);
    frame(bytes.toByteArray());
    while (true) {
      int size;
      try {
        size = input.readInt();
      } catch (EOFException end) {
        return;
      }
      if (size < 47 || size > MAX_REQUEST) throw new IOException("invalid frame size");
      byte[] frame = new byte[size];
      input.readFully(frame);
      DataInputStream body = new DataInputStream(new ByteArrayInputStream(frame));
      if (body.readInt() != MAGIC || body.readUnsignedShort() != VERSION)
        throw new IOException("invalid version");
      byte[] nonce = new byte[16];
      body.readFully(nonce);
      if (!Arrays.equals(nonce, generation)) throw new IOException("invalid generation");
      Header header = new Header();
      header.id = body.readLong();
      header.operation = body.readUnsignedByte();
      header.handle = body.readLong();
      header.revision = body.readLong();
      if (header.id <= 0) throw new IOException("invalid request id");
      if (header.operation == IDLE) {
        if (header.handle != 0 || header.revision != 0 || body.available() != 0)
          throw new IOException("invalid idle probe");
        Reply result = new Reply();
        if (!idle()) result.code = "jdbc_busy";
        reply(header, result);
        continue;
      }
      Job job = new Job(header, body);
      if (header.operation == CANCEL || header.operation == ABORT || header.operation == RETIRE) {
        if (body.available() != 8) throw new IOException("invalid control");
        controls.execute(
            () -> {
              try {
                control(job);
              } catch (Exception error) {
                Reply result = new Reply();
                result.code = "jdbc_cancel_unconfirmed";
                result.known = false;
                try {
                  reply(header, result);
                } catch (IOException failure) {
                  System.exit(2);
                }
              }
            });
        continue;
      }
      if ((header.operation != LOAD && header.operation != FETCH && header.operation != CLOSE_CURSOR
          && (header.operation < OPEN || header.operation > CLOSE))
          || jobs.putIfAbsent(header.id, job) != null) {
        throw new IOException("invalid operation");
      }
      try {
        execution.execute(() -> run(job));
      } catch (RejectedExecutionException overloaded) {
        jobs.remove(header.id, job);
        Reply result = new Reply();
        result.code = "jdbc_busy";
        reply(header, result);
      }
    }
  }

  public static void main(String[] arguments) {
    try {
      if (arguments.length != 1 || !arguments[0].matches("[0-9a-f]{32}")) return;
      byte[] generation = new byte[16];
      for (int i = 0; i < generation.length; i++) {
        generation[i] = (byte) Integer.parseInt(arguments[0].substring(i * 2, i * 2 + 2), 16);
      }
      Worker worker = new Worker(generation);
      try {
        worker.serve();
      } finally {
        for (Job job : worker.jobs.values())
          if (job.statement != null) {
            try {
              job.statement.cancel();
            } catch (SQLException ignored) {
            }
          }
        for (Managed managed : worker.connections.values()) {
          try {
            managed.connection.close();
          } catch (SQLException ignored) {
          }
        }
      }
    } catch (Exception error) {
      // No raw exception, SQL, descriptor or password on either stream.
      System.err.println("jdbc_worker_failed");
      System.exit(2);
    }
  }
}
