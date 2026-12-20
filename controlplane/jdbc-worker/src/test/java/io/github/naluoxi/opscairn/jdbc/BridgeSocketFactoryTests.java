package io.github.naluoxi.opscairn.jdbc;

import java.io.DataInputStream;
import java.net.InetAddress;
import java.net.ServerSocket;
import java.net.Socket;
import java.net.SocketException;
import java.net.Authenticator;
import java.net.PasswordAuthentication;
import java.util.Arrays;
import java.util.concurrent.CompletableFuture;
import java.util.concurrent.TimeUnit;

final class BridgeSocketFactoryTests {
  static void run() throws Exception {
    try (BridgeSocketFactory.Route route = BridgeSocketFactory.register("db.example", 18443, "ab".repeat(32), true)) {
      PasswordAuthentication scoped = Authenticator.requestPasswordAuthentication(
          "127.0.0.1", InetAddress.getLoopbackAddress(), route.port, "SOCKS5", "", "");
      if (scoped == null || !"opscairn".equals(scoped.getUserName())
          || !new String(scoped.getPassword()).equals("ab".repeat(32))) {
        throw new AssertionError("SOCKS credentials did not bind the original proxy port");
      }
      PasswordAuthentication foreign = Authenticator.requestPasswordAuthentication(
          "127.0.0.1", InetAddress.getLoopbackAddress(), route.port + 1, "SOCKS5", "", "");
      if (foreign != null) throw new AssertionError("SOCKS credentials leaked to another route");
      PasswordAuthentication protocol = Authenticator.requestPasswordAuthentication(
          "127.0.0.1", InetAddress.getLoopbackAddress(), route.port, "http", "", "");
      if (protocol != null) throw new AssertionError("SOCKS credentials leaked to another protocol");
    }
    try (ServerSocket server = new ServerSocket(0, 2, InetAddress.getByName("127.0.0.1"))) {
      server.setSoTimeout(2000);
      String token = "ab".repeat(32);
      try (BridgeSocketFactory.Route route = BridgeSocketFactory.register("database.invalid", server.getLocalPort(), token)) {
        CompletableFuture<Void> bridge = CompletableFuture.runAsync(() -> {
          try (Socket socket = server.accept()) {
            socket.setSoTimeout(2000);
            byte[] hello = new byte[36];
            new DataInputStream(socket.getInputStream()).readFully(hello);
            if (!Arrays.equals(hello, route.hello)) throw new AssertionError("bridge identity changed");
            socket.getOutputStream().write(new byte[] {1, 42});
          } catch (Exception error) {
            throw new RuntimeException(error);
          }
        });
        BridgeSocketFactory factory = new BridgeSocketFactory();
        try (Socket ignored = factory.createSocket("other.invalid", server.getLocalPort())) {
          throw new AssertionError("another target used this session route: " + ignored.isConnected());
        } catch (SocketException expected) {
        }
        try (Socket socket = factory.createSocket("database.invalid", server.getLocalPort())) {
          if (socket.getInputStream().read() != 42) throw new AssertionError("bridge bytes changed");
        }
        bridge.get(3, TimeUnit.SECONDS);
      }
      try (Socket ignored = new BridgeSocketFactory().createSocket("database.invalid", server.getLocalPort())) {
        throw new AssertionError("closed route was reused: " + ignored.isConnected());
      } catch (SocketException expected) {
      }
    }
    System.out.println("Bridge factory tests passed: session target, token and route retirement");
  }
}
