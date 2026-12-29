FROM debian:trixie-slim

RUN apt-get update \
 && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
      bash ca-certificates coreutils curl diffutils file findutils gawk git grep gzip \
      less patch procps python3 python3-venv ripgrep sed tar unzip util-linux xz-utils \
 && rm -rf /var/lib/apt/lists/* \
 && groupadd --gid 1000 workspace \
 && useradd --uid 1000 --gid 1000 --home-dir /workspace --no-create-home --shell /bin/bash workspace \
 && chmod 0755 /tmp /var/tmp /run/lock

# execd starts as root. The connector runs every user command as 1000:1000,
# with HOME and TMPDIR on the quota-limited session volume.
ENV EXECD_INIT_AUTH=true
WORKDIR /workspace
