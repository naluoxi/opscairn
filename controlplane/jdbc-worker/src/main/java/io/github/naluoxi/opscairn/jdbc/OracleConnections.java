package io.github.naluoxi.opscairn.jdbc;

import java.lang.reflect.InvocationTargetException;
import java.security.cert.X509Certificate;
import java.sql.Connection;
import java.sql.ConnectionBuilder;
import java.sql.Driver;
import java.util.Properties;
import javax.net.ssl.SSLContext;
import javax.net.ssl.TrustManager;
import javax.net.ssl.X509TrustManager;

/** Maintained public DataSource/ConnectionBuilder APIs from the selected JAR. */
final class OracleConnections {
  private OracleConnections() {}

  static Connection open(Driver driver, String url, Properties properties, String tlsMode)
      throws Exception {
    ClassLoader loader = driver.getClass().getClassLoader();
    Class<?> sourceType = Class.forName("oracle.jdbc.datasource.impl.OracleDataSource", true, loader);
    Class<?> builderType = Class.forName("oracle.jdbc.OracleConnectionBuilder", true, loader);
    try {
      Object source = sourceType.getConstructor().newInstance();
      sourceType.getMethod("setURL", String.class).invoke(source, url);
      sourceType.getMethod("setConnectionProperties", Properties.class).invoke(source, properties);
      Object builder = sourceType.getMethod("createConnectionBuilder").invoke(source);
      if (tlsMode.equals("require")) {
        // Explicit administrator choice: require TLS but do not authenticate
        // the server. This context belongs only to this connection builder.
        SSLContext context = SSLContext.getInstance("TLS");
        context.init(null, new TrustManager[] {new X509TrustManager() {
          @Override
          public X509Certificate[] getAcceptedIssuers() { return new X509Certificate[0]; }
          @Override
          public void checkClientTrusted(X509Certificate[] chain, String authType) {}
          @Override
          public void checkServerTrusted(X509Certificate[] chain, String authType) {}
        }}, null);
        builderType.getMethod("sslContext", SSLContext.class).invoke(builder, context);
      }
      return ((ConnectionBuilder) builder).build();
    } catch (InvocationTargetException error) {
      Throwable cause = error.getCause();
      if (cause instanceof Exception) throw (Exception) cause;
      throw error;
    }
  }
}
