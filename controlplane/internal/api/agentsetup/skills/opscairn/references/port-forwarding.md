# Forward TCP ports

Identify the device running OpenSSH, the selected host, the listener address and port, the destination and the required lifetime. Confirm which machine must reach the service. Start with loopback listeners. A cloud client's `127.0.0.1` is private to that client.

Use [temporary SSH access](ssh-gateway.md) for the exact route. Check support on the selected route. Older Agents may require an upgrade. A saved SSH server may restrict forwarding through `AllowTcpForwarding`, `PermitOpen` or `PermitListen`. Keep all host, identity and connection options in the terminal example. Replace only `-t` with one of these argument sets before `-- "$host"`.

| Requested path | OpenSSH arguments |
| --- | --- |
| Client port 15432 to PostgreSQL on the selected host | `-N -o ExitOnForwardFailure=yes -L '127.0.0.1:15432:127.0.0.1:5432'` |
| Client port 18080 to another machine reachable from the selected host | `-N -o ExitOnForwardFailure=yes -L '127.0.0.1:18080:192.168.1.20:8080'` |
| Selected host port 8080 back to client port 3000 | `-N -o ExitOnForwardFailure=yes -R '127.0.0.1:8080:127.0.0.1:3000'` |

Use fixed ports from 1 to 65535. Bracket IPv6 addresses inside forwarding arguments. For `-L` the selected host makes the final connection. Use a numeric unicast or loopback IP. `localhost` maps to `127.0.0.1`. Other hostnames, link-local, scoped, unspecified and multicast addresses are unsupported. The same destination limits apply to SOCKS (`-D`), stdio (`-W`) and jump hosts (`-J`). A jump needs independent host verification and credentials for the final server. Configure gateway options on the jump host explicitly.

For `-R` the client makes the final connection. A saved SSH route requires administrator confirmation of the target's effective `GatewayPorts`. With `no`, bind only `127.0.0.1` or `::1`. With `clientspecified`, request an explicit address. An unconfirmed setting or `yes` blocks reverse forwarding. Only expose a listener beyond loopback at the user's request. Remote exposure also requires the server's external listen setting. Prefer a specific interface. Wildcards like `0.0.0.0` or `::` can expose a service on every interface.

Keep the local process handle. Check the actual bind on the listening machine and test the service through it when authorized. `ExitOnForwardFailure` cannot confirm that the destination works. Report the listener location, verification status and expiry. Keep the process alive for the requested duration, subject to expiry and disconnects. On stop, follow the [cleanup steps](ssh-gateway.md#recover-and-close) and verify that the listener closed.
