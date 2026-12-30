FROM debian:trixie-slim

ARG APT_MIRROR
# The slim base has no CA bundle until ca-certificates is installed.
RUN --mount=type=secret,id=apt_ca,mode=0444 set -eu; \
    set --; \
    if [ -n "${APT_MIRROR:-}" ]; then \
        sources=/etc/apt/sources.list.d/debian.sources; \
        sed -i "s|^URIs: http://deb\\.debian\\.org/debian|URIs: $APT_MIRROR/debian|" "$sources"; \
        grep -Fxq "URIs: $APT_MIRROR/debian" "$sources"; \
        grep -Fxq "URIs: $APT_MIRROR/debian-security" "$sources"; \
        case "$APT_MIRROR" in https://*) set -- -o Acquire::https::CAInfo=/run/secrets/apt_ca ;; esac; \
    fi; \
    apt-get "$@" -o APT::Update::Error-Mode=any update \
 && DEBIAN_FRONTEND=noninteractive apt-get "$@" install -y --no-install-recommends \
      bash ca-certificates coreutils curl diffutils file findutils gawk git grep gzip jq \
      less patch procps python3 python3-venv ripgrep sed tar unzip util-linux xz-utils \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd --gid 1000 workspace \
 && useradd --uid 1000 --gid 1000 --home-dir /workspace --no-create-home --shell /bin/bash workspace \
 && chmod 0755 /tmp /var/tmp /run/lock

# execd starts as root. The connector runs every user command as 1000:1000,
# with HOME and TMPDIR on the quota-limited session volume.
ENV EXECD_INIT_AUTH=true
WORKDIR /workspace
