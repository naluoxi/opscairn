# OpsCairn Panel image. Export Agent downloads with --target agent-release.
FROM node:22-alpine AS web

WORKDIR /src/web
COPY LICENSE /src/LICENSE
COPY web/ ./
RUN corepack enable \
 && corepack prepare pnpm@10.18.3 --activate \
 && pnpm install --frozen-lockfile \
 && pnpm run build

# 仅编译自有 Java worker；驱动在用户显式下载后进入持久卷。
FROM debian:trixie-slim AS jdbc
RUN apt-get update \
 && apt-get install -y --no-install-recommends openjdk-21-jdk-headless python3 \
 && rm -rf /var/lib/apt/lists/*
WORKDIR /src
COPY controlplane/jdbc-worker controlplane/jdbc-worker
COPY scripts/ci/build_jdbc_worker.py scripts/ci/build_jdbc_worker.py
RUN python3 scripts/ci/build_jdbc_worker.py --test --output /out/worker.jar

# All Panel targets and the Release export share one native cross-compilation stage.
FROM --platform=$BUILDPLATFORM golang:1.27.2-trixie@sha256:47667934874913a449b96faa7ef4777fa285d9ec29126ee80ed61c45b7cccf0e AS agents

WORKDIR /src
ENV CGO_ENABLED=0 GOTOOLCHAIN=local
RUN apt-get update \
 && apt-get install -y --no-install-recommends python3 \
 && rm -rf /var/lib/apt/lists/*
COPY go.work go.work.sum LICENSE ./
COPY sandbox/go.* sandbox/
COPY agent/ agent/
COPY controlplane/ controlplane/
COPY proto/ proto/
COPY scripts/ci/ scripts/ci/
COPY deploy/windows/ deploy/windows/
ARG SOURCE_REVISION
ARG RELEASE_VERSION
RUN python3 scripts/ci/agent_assets.py --source-revision "$SOURCE_REVISION" \
 && mkdir -p dist/agent-scripts \
 && cd dist \
 && export LC_ALL=C \
 && sha256sum agent-assets/* > agent-release.sha256 \
 && if [ -n "$RELEASE_VERSION" ]; then sha256sum agent-scripts/* >> agent-release.sha256; fi

# Only the release export builds the independent Linux connector.
FROM agents AS sandbox-release
COPY sandbox/ sandbox/
COPY deploy/sandbox/ deploy/sandbox/
COPY deploy/install-sandbox.sh deploy/
RUN python3 scripts/ci/sandbox_assets.py --source-revision "$SOURCE_REVISION"

FROM scratch AS agent-release
COPY --from=sandbox-release /src/dist/sandbox/ /sandbox/
COPY --from=agents /src/dist/agent-assets/ /agent-assets/
COPY --from=agents /src/dist/agent-scripts/ /agent-scripts/

FROM agents AS build
ARG TARGETARCH
RUN case "$TARGETARCH" in amd64|arm64) ;; *) echo "Unsupported Panel architecture: $TARGETARCH" >&2; exit 1 ;; esac
COPY --from=web /src/web/dist /src/web/dist
RUN python3 scripts/ci/go_notices.py --product panel \
 && python3 scripts/ci/web_assets.py \
 && cp dist/agent-assets/agent-manifest.json controlplane/internal/agentinstall/assets/release-manifest.json \
 && panel_version="$(python3 -c 'import json; print(json.load(open("dist/agent-assets/agent-manifest.json"))["version"])')" \
 && GOARCH="$TARGETARCH" go build -mod=readonly -trimpath -buildvcs=false \
      -ldflags "-X github.com/naluoxi/opscairn/controlplane/internal/agentinstall.buildCommit=$SOURCE_REVISION -X github.com/naluoxi/opscairn/controlplane/internal/agentapi.serverVersion=$panel_version" \
      -o /out/controlplane ./controlplane/cmd/controlplane


# Build the same Guacamole protocol version as the embedded browser client.
FROM debian:trixie-slim AS guacd
RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      autoconf automake build-essential libtool-bin pkg-config freerdp3-dev \
      libcairo2-dev libjpeg-dev libpng-dev libssl-dev libwebp-dev uuid-dev \
 && rm -rf /var/lib/apt/lists/*
ADD --checksum=sha256:913b05d19beabed4a3066e6e2be3078783048f55c7a9d2e3a012897a8766c245 \
    https://codeload.github.com/apache/guacamole-server/tar.gz/refs/tags/1.6.0 /tmp/guacamole.tar.gz
COPY deploy/guacd/shared-drive.patch /tmp/shared-drive.patch
COPY deploy/guacd/strict-pin.patch /tmp/strict-pin.patch
RUN mkdir /src && tar -xzf /tmp/guacamole.tar.gz -C /src --strip-components=1 \
 && cd /src \
 && patch -p1 < /tmp/shared-drive.patch \
 && patch -p1 < /tmp/strict-pin.patch \
 && autoreconf -fi \
 && CPPFLAGS=-Wno-error=deprecated-declarations ./configure --without-ssh --without-telnet --without-vnc --disable-kubernetes \
      --disable-guacenc --disable-guaclog \
 && make -j "$(nproc)" \
 && make DESTDIR=/out install \
 && find /out -name '*.la' -delete \
 && test -e /out/usr/local/lib/libguac-client-rdp.so \
 && install -D -m 0644 LICENSE /out/usr/local/share/doc/guacd/LICENSE \
 && install -D -m 0644 NOTICE /out/usr/local/share/doc/guacd/NOTICE \
 && install -m 0644 /tmp/shared-drive.patch /tmp/strict-pin.patch /out/usr/local/share/doc/guacd/

FROM debian:trixie-slim

RUN apt-get update \
 && apt-get install -y --no-install-recommends \
      acl ca-certificates fonts-dejavu-core openjdk-21-jre-headless passwd samba samba-common-bin \
      libfreerdp-client3-3 libfreerdp3-3 libwinpr3-3 libcairo2 libjpeg62-turbo libpng16-16t64 libwebp7 \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd --gid 1000 guacd \
 && useradd --system --uid 1000 --gid 1000 --home-dir /var/lib/guacd --create-home --shell /usr/sbin/nologin guacd \
 && mkdir -m 0711 -p /run/opscairn-space /usr/share/opscairn-spaceowner/accounts \
 && ln -s /usr/share/opscairn-spaceowner/accounts /run/opscairn-space/accounts \
 && cp /etc/passwd /etc/group /etc/shadow /etc/gshadow /usr/share/opscairn-spaceowner/accounts/ \
 && for name in passwd group shadow gshadow; do \
      rm "/etc/$name"; \
      ln -s "/run/opscairn-space/accounts/$name" "/etc/$name"; \
    done
COPY --from=guacd /out/ /
RUN ldconfig
COPY deploy/licenses /usr/local/share/doc/opscairn/licenses
COPY LICENSE THIRD_PARTY.md /usr/local/share/doc/opscairn/
COPY --from=build /src/dist/licenses/ /usr/local/share/doc/opscairn/licenses/
COPY --from=web /src/web/dist/licenses /usr/local/share/doc/opscairn/web/dist/licenses/
COPY --from=jdbc /out/ /usr/local/share/opscairn/jdbc/
ENV WORKSPACE_JDBC_WORKER_JAR=/usr/local/share/opscairn/jdbc/worker.jar \
    WORKSPACE_DATA_DIR=/var/lib/opscairn
COPY --from=build /out/controlplane /usr/local/bin/controlplane
# CI compares the published image to the Release export before attaching any files.
COPY --from=agents /src/dist/agent-release.sha256 /usr/local/share/opscairn/
ARG SOURCE_REVISION
ARG RELEASE_VERSION
LABEL org.opencontainers.image.title="OpsCairn Panel" \
      org.opencontainers.image.description="Self-hosted console for server management, database operations, and AI-assisted troubleshooting." \
      org.opencontainers.image.url="https://github.com/naluoxi/opscairn" \
      org.opencontainers.image.source="https://github.com/naluoxi/opscairn" \
      org.opencontainers.image.documentation="https://github.com/naluoxi/opscairn/blob/main/docs/install.md" \
      org.opencontainers.image.licenses="MIT" \
      org.opencontainers.image.version="${RELEASE_VERSION:-dev}" \
      org.opencontainers.image.revision="$SOURCE_REVISION"
ENTRYPOINT ["/usr/local/bin/controlplane"]
CMD ["-config", "/etc/opscairn/config.yaml", "-env", ""]
