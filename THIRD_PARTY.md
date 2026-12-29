# Third-party software

[简体中文](docs/zh-CN/third-party.md)

OpsCairn's own code is released under the [MIT License](LICENSE). Third-party components keep their own copyrights, licenses and notices. This file explains where to find them.

- **Agent packages.** Each package contains `LICENSE`, the OpsCairn license, and `THIRD-PARTY-NOTICES.txt`, which lists the Go modules compiled into the Agent with their exact versions, source archives and full license texts.
- **Sandbox packages.** Each Linux Connector archive includes its own `LICENSE` and `THIRD-PARTY-NOTICES.txt`. The [OpenSandbox Go SDK](https://github.com/opensandbox-group/OpenSandbox/tree/release-1.3.1/sdks/sandbox/go) is licensed under Apache-2.0. Deployment pulls the Server, execd and egress images separately.
- **Panel images (linux/amd64 and linux/arm64).** `/usr/local/share/doc/opscairn/` contains this file and the project license. `licenses/panel.txt` in that folder lists the Go modules compiled into the Panel in the same way. The MySQL Go driver is licensed under MPL-2.0; its source is available from the archive listed for that version.
- **Web console.** The console serves `/licenses/index.html`, which lists the licenses and attributions of the frontend dependencies, fonts and icons, including the upstream LICENSE and NOTICE of the Apache Guacamole JavaScript client. The page also offers the complete noVNC source used in the build, with OpsCairn's changes to touchpad click handling and H.264 decoder detection. noVNC is licensed under MPL-2.0, and files it bundles keep their own notices. The same archive is in the image at `/usr/local/share/doc/opscairn/web/dist/licenses/noVNC-source.tar.gz`.
- **Apache Guacamole Server 1.6.0.** The guacd in the image carries OpsCairn's changes to RDP shared-drive path handling and server certificate fingerprint checks. `/usr/local/share/doc/guacd/` contains the upstream LICENSE and NOTICE and both patches. The upstream source is at [apache/guacamole-server 1.6.0](https://github.com/apache/guacamole-server/tree/1.6.0). Copyright notices for the other Debian packages in the image are in `/usr/share/doc/<package>/copyright`.

When you build from source, `python3 scripts/ci/go_notices.py` writes `agent.txt`, `panel.txt` and `sandbox.txt` to `dist/licenses/`, matching your Go toolchain, dependency versions and target platforms.
