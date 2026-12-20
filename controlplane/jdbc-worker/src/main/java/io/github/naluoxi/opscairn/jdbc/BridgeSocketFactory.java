package io.github.naluoxi.opscairn.jdbc;

import java.io.IOException;
import java.io.OutputStream;
import java.net.Authenticator;
import java.net.InetAddress;
import java.net.InetSocketAddress;
import java.net.Socket;
import java.net.SocketAddress;
import java.net.SocketException;
import java.net.PasswordAuthentication;
import java.util.concurrent.ConcurrentHashMap;
import java.util.concurrent.ConcurrentMap;
import javax.net.SocketFactory;

/** Session-bound sockets for an authenticated, destination-free Go bridge. */
public final class BridgeSocketFactory extends SocketFactory {
  private static final ConcurrentMap<Integer, Route> routes = new ConcurrentHashMap<>();

  static {
    // The JDK's public SOCKS socket API asks the default Authenticator from
    // its own connection thread. Resolve only our original loopback proxy
    // port; this is a per-session registry, never a global current target.
    Authenticator.setDefault(new Authenticator() {
      @Override
      protected PasswordAuthentication getPasswordAuthentication() {
        Route route = routes.get(getRequestingPort());
        if (route == null || !route.socks
            || !"127.0.0.1".equals(getRequestingHost())
            || !"SOCKS5".equalsIgnoreCase(getRequestingProtocol())) return null;
        return new PasswordAuthentication("opscairn", route.password.toCharArray());
      }
    });
  }

  static final class Route implements AutoCloseable {
    final String host;
    final int port;
    final byte[] hello;
    final String password;
    final boolean socks;

    Route(String host, int port, String token, boolean socks) {
      this.host = host;
      this.port = port;
      this.password = token;
      this.socks = socks;
      this.hello = new byte[36];
      hello[0] = 'O';
      hello[1] = 'C';
      hello[2] = 'J';
      hello[3] = 'B';
      for (int i = 0; i < 32; i++) {
        hello[i + 4] = (byte) Integer.parseInt(token.substring(i * 2, i * 2 + 2), 16);
      }
    }

    @Override
    public void close() {
      routes.remove(port, this);
    }
  }

  static Route register(String host, int port, String token) throws IOException {
    return register(host, port, token, false);
  }

  static Route register(String host, int port, String token, boolean socks) throws IOException {
    Route route = new Route(host, port, token, socks);
    if (routes.putIfAbsent(port, route) != null) throw new IOException("bridge route conflict");
    return route;
  }

  private static final class RoutedSocket extends Socket {
    @Override
    public void connect(SocketAddress target, int timeout) throws IOException {
      if (!(target instanceof InetSocketAddress)) throw new SocketException("invalid bridge target");
      InetSocketAddress address = (InetSocketAddress) target;
      Route route = routes.get(address.getPort());
      if (route == null || route.socks || !route.host.equalsIgnoreCase(address.getHostString())) {
        throw new SocketException("bridge route unavailable");
      }
      try {
        super.connect(new InetSocketAddress("127.0.0.1", route.port), Math.min(5000, timeout > 0 ? timeout : 5000));
        int previous = getSoTimeout();
        setSoTimeout(5000);
        OutputStream output = getOutputStream();
        output.write(route.hello);
        output.flush();
        if (getInputStream().read() != 1) throw new SocketException("bridge admission failed");
        setSoTimeout(previous);
      } catch (IOException error) {
        close();
        throw error;
      }
    }

    @Override
    public void connect(SocketAddress target) throws IOException {
      connect(target, 5000);
    }
  }

  public BridgeSocketFactory() {}

  @Override
  public Socket createSocket() {
    return new RoutedSocket();
  }

  @Override
  public Socket createSocket(String host, int port) throws IOException {
    Socket socket = createSocket();
    socket.connect(InetSocketAddress.createUnresolved(host, port));
    return socket;
  }

  @Override
  public Socket createSocket(InetAddress host, int port) throws IOException {
    return createSocket(host.getHostAddress(), port);
  }

  @Override
  public Socket createSocket(String host, int port, InetAddress local, int localPort) throws IOException {
    throw new SocketException("local binding is unavailable");
  }

  @Override
  public Socket createSocket(InetAddress host, int port, InetAddress local, int localPort) throws IOException {
    throw new SocketException("local binding is unavailable");
  }
}
