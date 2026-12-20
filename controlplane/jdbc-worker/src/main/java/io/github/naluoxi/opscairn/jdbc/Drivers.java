package io.github.naluoxi.opscairn.jdbc;

import java.io.DataInputStream;
import java.io.IOException;
import java.io.InputStream;
import java.net.URL;
import java.net.URLClassLoader;
import java.nio.file.Files;
import java.nio.file.Path;
import java.security.MessageDigest;
import java.sql.Driver;
import java.util.ArrayList;
import java.util.HashMap;
import java.util.List;
import java.util.Map;

/** Process-lifetime driver binding; no POM resolution or downloads. */
final class Drivers {
  private final Loader loader = new Loader();
  private final Map<String, Selection> engines = new HashMap<>();
  private final Map<String, String> classArtifacts = new HashMap<>();

  private static final class Loader extends URLClassLoader {
    Loader() {
      // Drivers can see our SocketFactory through the application parent.
      // Driver JARs still enter only this fixed, integrity-checked loader.
      super(new URL[0], Drivers.class.getClassLoader());
    }

    void append(URL path) {
      super.addURL(path);
    }
  }

  private static final class Selection {
    final String release;
    final Driver driver;

    Selection(String release, Driver driver) {
      this.release = release;
      this.driver = driver;
    }
  }

  synchronized String load(DataInputStream body) throws Exception {
    String engine = Worker.text(body, 32);
    String release = Worker.text(body, 128);
    String driverClass = Worker.text(body, 128);
    String expected =
        engine.equals("oracle")
            ? "oracle.jdbc.OracleDriver"
            : engine.equals("postgres")
                ? "org.postgresql.Driver"
                : engine.equals("mysql") || engine.equals("mariadb")
                    ? "org.mariadb.jdbc.Driver"
                    : "";
    int count = body.readInt();
    if (expected.isEmpty() || !expected.equals(driverClass) || count < 1 || count > 8)
      throw new IOException("invalid driver selection");
    List<URL> paths = new ArrayList<>();
    StringBuilder identity = new StringBuilder();
    for (int i = 0; i < count; i++) {
      Path path = Path.of(Worker.text(body, 4096));
      String expectedHash = Worker.text(body, 64);
      if (!path.isAbsolute()
          || !Files.isRegularFile(path)
          || Files.size(path) > 16 * 1024 * 1024
          || !expectedHash.matches("[a-f0-9]{64}"))
        throw new IOException("invalid driver artifact");
      MessageDigest digest = MessageDigest.getInstance("SHA-256");
      try (InputStream source = Files.newInputStream(path)) {
        byte[] buffer = new byte[16384];
        int read;
        while ((read = source.read(buffer)) >= 0) digest.update(buffer, 0, read);
      }
      StringBuilder actual = new StringBuilder();
      for (byte value : digest.digest()) actual.append(String.format("%02x", value & 255));
      if (!actual.toString().equals(expectedHash))
        throw new IOException("driver integrity mismatch");
      identity.append(expectedHash).append(';');
      paths.add(path.toUri().toURL());
    }
    if (body.available() != 0) throw new IOException("invalid driver payload");
    Selection previous = engines.get(engine);
    String existing = classArtifacts.get(driverClass);
    if (previous != null && !previous.release.equals(release)
        || existing != null && !existing.equals(identity.toString())) return "jdbc_driver_conflict";
    if (previous != null) return "ok";
    // Bind the identity before initialization. A failed/partial class load
    // cannot be replaced by another version inside this process.
    classArtifacts.put(driverClass, identity.toString());
    for (URL path : paths) loader.append(path);
    Driver driver;
    try {
      driver =
          (Driver) Class.forName(driverClass, true, loader).getDeclaredConstructor().newInstance();
    } catch (ReflectiveOperationException | LinkageError unavailable) {
      return "jdbc_driver_unavailable";
    }
    engines.put(engine, new Selection(release, driver));
    return "ok";
  }

  synchronized Driver get(String engine) {
    Selection selected = engines.get(engine);
    return selected == null ? null : selected.driver;
  }
}
