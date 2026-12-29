# 第三方许可证与源码

[English](../../THIRD_PARTY.md) · [项目首页](../../README.zh-CN.md)

OpsCairn 自有代码采用 [MIT 许可证](../../LICENSE)。第三方组件保留各自的版权、许可证和声明，本文说明其获取位置。

- **Agent 安装包**：根目录中的 `LICENSE` 为 OpsCairn 的许可证，`THIRD-PARTY-NOTICES.txt` 列出编入 Agent 的 Go 组件及其精确版本、源码归档和许可证全文。
- **Sandbox 安装包**包含 `LICENSE` 和 `THIRD-PARTY-NOTICES.txt`，列出各个 Linux Connector 的 Go 依赖及其许可。[OpenSandbox Go SDK](https://github.com/opensandbox-group/OpenSandbox/tree/release-1.3.1/sdks/sandbox/go) 使用 Apache-2.0 许可证。Server、execd 和 egress 镜像在部署时单独拉取。
- **Panel 镜像（linux/amd64 和 linux/arm64）**：`/usr/local/share/doc/opscairn/` 中包含本说明和项目许可证，其中的 `licenses/panel.txt` 以相同方式列出编入 Panel 的 Go 组件。MySQL Go 驱动采用 MPL-2.0 许可证，其源码可从声明中对应版本的归档获取。
- **Web 控制台**：控制台的 `/licenses/index.html` 列出前端依赖、字体和图标的许可证与署名，包括 Apache Guacamole JavaScript 客户端上游的 LICENSE 和 NOTICE。该页面同时提供本次构建所用 noVNC 的完整源码，包含 OpsCairn 对触控板点击处理和 H.264 解码能力检测的修改。noVNC 采用 MPL-2.0 许可证，其中的第三方文件保留各自的声明。镜像中也可通过 `/usr/local/share/doc/opscairn/web/dist/licenses/noVNC-source.tar.gz` 获取该源码。
- **Apache Guacamole Server 1.6.0**：镜像中的 guacd 包含 OpsCairn 对 RDP 共享磁盘路径处理和服务器证书指纹校验的修改。`/usr/local/share/doc/guacd/` 中保留上游的 LICENSE、NOTICE 和这两个补丁，上游源码见 [apache/guacamole-server 1.6.0](https://github.com/apache/guacamole-server/tree/1.6.0)。镜像中其他 Debian 软件包的版权说明位于 `/usr/share/doc/<包名>/copyright`。

从源码构建时，执行 `python3 scripts/ci/go_notices.py` 会在 `dist/licenses/` 中生成 `agent.txt`、`panel.txt` 和 `sandbox.txt`，其内容与当前的 Go 工具链、依赖版本和目标平台一致。
