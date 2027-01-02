#!/usr/bin/env bash
set +x
set -euo pipefail
umask 077
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
unset DOCKER_HOST DOCKER_CONTEXT DOCKER_TLS_VERIFY DOCKER_TLS DOCKER_CERT_PATH

version='@VERSION@'
unit=opscairn-sandbox
etc=/etc/$unit
state=/var/lib/$unit
lib=/usr/local/lib/$unit
system=/etc/systemd/system
panel='' grpc='' endpoint='' api_key_file='' image=''
kubeconfig='' namespace='' storage_class='' dir='' previous=''
workspace_cidrs='' control_cidrs='' apt_mirror=''
# Do not inherit the export flag from a caller's environment variable.
unset token
token=${OPSCAIRN_SANDBOX_TOKEN:-}
unset OPSCAIRN_SANDBOX_TOKEN
install_docker=no
prompt_token=no

die() { printf '%s\n' "$*" >&2; exit 1; }

enroll_connector() {
    if [[ $prompt_token == yes ]]; then
        # The script itself may arrive over stdin. Read only from the terminal.
        IFS= read -r -s -p 'Sandbox registration token: ' token </dev/tty ||
            die 'Cannot read the registration token. Use an interactive terminal or OPSCAIRN_SANDBOX_TOKEN.'
        printf '\n' >&2
        [[ $token =~ ^[A-Za-z0-9._=-]+$ ]] || die 'A registration token is required'
    fi
    [[ -n $token ]] || return 0
    local resume=no
    if [[ -n $previous ]] && systemctl is-active --quiet "$unit"; then
        # Keep automatic renewal and manual re-enrollment from replacing
        # the same identity file concurrently.
        systemctl stop "$unit"
        resume=yes
    fi
    # Only the one-shot enrollment process inherits the token. Service restarts
    # reuse the installed key and certificate without retrying enrollment.
    if ! OPSCAIRN_SANDBOX_TOKEN="$token" setpriv --reuid "$unit" --regid "$unit" --clear-groups --no-new-privs \
        "$lib/opscairn-sandbox" -config "${1:-$etc/config.json}" -enroll-only; then
        unset token
        if [[ $resume == yes ]]; then systemctl start "$unit" || die 'Registration failed and the previous service could not restart'; fi
        die 'Registration failed. Check the Panel connection and retry with --upgrade --prompt-token or a fresh OPSCAIRN_SANDBOX_TOKEN.'
    fi
    unset token
}

activate_connector() {
    if [[ -n $previous ]]; then
        # A cancelled prompt or rejected token must not change the running
        # node's address. Test the staged configuration before publishing it.
        enroll_connector "$etc/config.json.new"
        mv -f "$etc/config.json.new" "$etc/config.json"
    else
        enroll_connector
    fi
}

usage() {
    cat <<'EOF'
install-sandbox.sh --panel https://panel.example --grpc panel.example:9091 [--prompt-token | --token TOKEN]
                   [--dir PACKAGE_DIR] [--install-docker] [--apt-mirror BASE_URL] [--control-cidrs CIDR,...]
                   [--endpoint URL --api-key-file FILE --image OCI_REFERENCE
                    [--kubeconfig FILE --namespace NAME --storage-class NAME
                     --workspace-cidrs CIDR,...]]
install-sandbox.sh --upgrade [--dir PACKAGE_DIR] [--apt-mirror BASE_URL] [--grpc HOST:PORT] [--prompt-token | --token TOKEN]

--prompt-token reads silently from the terminal. For automation, set OPSCAIRN_SANDBOX_TOKEN.
--apt-mirror sets the managed Workspace build's Debian and Debian Security mirror
(e.g. https://mirrors.ustc.edu.cn). Upgrades reuse the saved mirror by default.
--upgrade preserves the installed gRPC address unless --grpc is explicitly supplied.

Set OPSCAIRN_SANDBOX_TOKEN to avoid passing a token on the command line.
--endpoint uses an existing OpenSandbox 1.3.1 service on this Docker host
or a Kubernetes installation with a dedicated PVC account.
Kubernetes requires both --workspace-cidrs (all Pod address pools) and
--control-cidrs (all cluster control addresses). Docker detects its bridge
automatically and accepts only optional additional --control-cidrs.
EOF
}

while (( $# )); do
    case $1 in
        -h|--help) usage; exit 0 ;;
        --install-docker) install_docker=yes ;;
        --upgrade) previous=$etc ;;
        --prompt-token) prompt_token=yes ;;
        --panel|--grpc|--token|--dir|--endpoint|--api-key-file|--image|--kubeconfig|--namespace|--storage-class|--workspace-cidrs|--control-cidrs|--apt-mirror)
            [[ -n ${2:-} ]] || die "Missing value for $1"
            option=${1#--}
            option=${option//-/_}
            if [[ $option == *_cidrs && -n ${!option} ]]; then
                die "Specify $1 once as a comma-separated list"
            fi
            printf -v "$option" '%s' "$2"
            shift ;;
        *) die 'Unknown argument. See --help.' ;;
    esac
    shift
done

if [[ $prompt_token == yes ]]; then
    [[ -z $token ]] || die 'Choose one registration token input method'
    [[ -t 2 ]] || die 'Use --prompt-token in an interactive terminal or set OPSCAIRN_SANDBOX_TOKEN'
fi
[[ $(uname -s) == Linux && -d /run/systemd/system ]] || die 'Linux with systemd is required'
[[ $EUID == 0 ]] || die 'Run as root on the execution node'
case $(uname -m) in
    x86_64) arch=amd64; checksum='@SHA256_amd64@' ;;
    aarch64|arm64) arch=arm64; checksum='@SHA256_arm64@' ;;
    *) die 'Expected Linux amd64 or arm64' ;;
esac
[[ $checksum =~ ^[a-f0-9]{64}$ ]] || die 'Use the release installer or run make sandbox-assets'
for tool in python3 tar sha256sum systemctl systemd-creds flock install setpriv; do
    command -v "$tool" >/dev/null || die "Missing $tool"
done
systemd_version=$(systemctl --version)
[[ $systemd_version =~ ^systemd[[:space:]]+([0-9]+) && ${BASH_REMATCH[1]} -ge 250 ]] ||
    die 'Encrypted credentials require systemd 250 or later'
python3 -I -c 'import sys;sys.exit(sys.version_info<(3,9))' || die 'Python 3.9+ is required'
exec 9>/run/opscairn-sandbox-install.lock
flock -n 9 || die 'Another installation is running'

if [[ -n $previous ]]; then
    [[ -f $etc/deployment.json && -f $etc/config.json ]] || die 'No existing installation'
    [[ -z $panel$endpoint$api_key_file$image$kubeconfig$namespace$storage_class$workspace_cidrs$control_cidrs ]] ||
        die 'Upgrade preserves the existing configuration'
else
    [[ -n $panel && -n $grpc ]] || die 'Specify --panel and --grpc'
    [[ ! -e $etc/config.json && ! -e $state/identity.json ]] || die 'Existing installation. Use --upgrade'
    if [[ -n $endpoint$api_key_file$image ]]; then
        [[ -n $endpoint && -f $api_key_file && -n $image ]] ||
            die 'Specify --endpoint, --api-key-file and --image together'
    fi
    if [[ -n $kubeconfig$namespace$storage_class ]]; then
        [[ -n $endpoint && -f $kubeconfig && -n $namespace && -n $storage_class ]] ||
            die 'Specify --kubeconfig, --namespace and --storage-class with --endpoint'
        [[ -n $workspace_cidrs && -n $control_cidrs ]] ||
            die 'Kubernetes requires --workspace-cidrs and --control-cidrs'
    elif [[ -n $workspace_cidrs ]]; then
        die 'Docker detects its bridge automatically. Omit --workspace-cidrs'
    fi
fi
if [[ $prompt_token != yes && ( ! -s $state/identity.json || -n $token ) ]]; then
    [[ $token =~ ^[A-Za-z0-9._=-]+$ ]] || die 'A registration token is required'
fi
if [[ -s $state/identity.json && ! -s $state/client.key ]]; then
    die 'Restore the original connector private key before upgrading'
fi

tmp=$(mktemp -d)
trap 'rm -rf -- "$tmp"' EXIT
archive=opscairn-sandbox-$version-linux-$arch.tar.gz
if [[ -n $dir ]]; then
    cp -- "$dir/$archive" "$tmp/package.tar.gz"
else
    curl -fsSL --proto '=https' --proto-redir '=https' --retry 3 \
        "https://github.com/naluoxi/opscairn/releases/download/$version/$archive" -o "$tmp/package.tar.gz"
fi
printf '%s  %s\n' "$checksum" "$tmp/package.tar.gz" | sha256sum --check --status ||
    die 'Connector package checksum mismatch'
tar -xzf "$tmp/package.tar.gz" -C "$tmp"
python3 -I "$tmp/configure.py" "$tmp" "$version" "$panel" "$grpc" "$endpoint" \
    "$api_key_file" "$image" "$namespace" "$storage_class" "$previous" \
    "$workspace_cidrs" "$control_cidrs" "$apt_mirror"

install_engine() {
    if [[ $install_docker != yes ]]; then
        if [[ -t 0 ]]; then
            read -r -p 'Docker not found. Install Docker CE? [y/N] ' reply
        elif [[ -p /dev/stdin && -t 2 && -r /dev/tty ]]; then
            read -r -p 'Docker not found. Install Docker CE? [y/N] ' reply </dev/tty
        else
            die 'Docker not found. Run with --install-docker to install Docker CE'
        fi
        [[ $reply == [yY] ]] || die 'Docker installation cancelled'
    fi
    # Use Docker's signed APT repository. Never replace existing packages.
    . /etc/os-release
    case "$ID" in debian|ubuntu) ;; *) die 'Install Docker Engine manually on this distribution' ;; esac
    install -d -m 0755 /etc/apt/keyrings
    curl -fsSL --proto '=https' --proto-redir '=https' "https://download.docker.com/linux/$ID/gpg" -o "$tmp/docker.asc"
    printf '%s  %s\n' 1500c1f56fa9e26b9b8f42452a553675796ade0807cdce11975eb98170b3a570 "$tmp/docker.asc" |
        sha256sum --check --status || die 'Unexpected Docker signing key'
    install -m 0644 "$tmp/docker.asc" /etc/apt/keyrings/opscairn-docker.asc
    printf 'deb [arch=%s signed-by=/etc/apt/keyrings/opscairn-docker.asc] https://download.docker.com/linux/%s %s stable\n' \
        "$arch" "$ID" "$VERSION_CODENAME" > "$tmp/docker.list"
    if [[ -e /etc/apt/sources.list.d/opscairn-docker.list ]]; then
        cmp -s "$tmp/docker.list" /etc/apt/sources.list.d/opscairn-docker.list ||
            die 'Unexpected existing Docker repository configuration'
    else
        install -m 0644 "$tmp/docker.list" /etc/apt/sources.list.d/opscairn-docker.list
    fi
    apt-get update
    DEBIAN_FRONTEND=noninteractive apt-get install -y --no-remove --no-upgrade --no-install-recommends \
        docker-ce docker-ce-cli containerd.io docker-buildx-plugin
    systemctl enable --now docker
}

args=$(cat "$tmp/volume-args")
if [[ $args == docker* ]]; then
    for tool in mkfs.ext4 findmnt losetup mount umount nproc; do
        command -v "$tool" >/dev/null || die "Missing $tool"
    done
    losetup -f >/dev/null || die 'Loop devices are required'
    (( $(nproc) >= 1 && $(awk '/MemTotal:/ { print $2 }' /proc/meminfo) >= 2621440 )) ||
        die 'At least one CPU and 2.5 GiB RAM are required'
    if [[ -z $previous ]]; then
        (( $(df -Pk /var/lib | awk 'END {print $4}') >= 8388608 )) || die 'Need 8 GiB free on /var/lib'
    fi
    if ! command -v docker >/dev/null && ! command -v dockerd >/dev/null && [[ ! -S /var/run/docker.sock ]]; then
        install_engine
    fi
    [[ -x /usr/bin/docker ]] || die 'Expected /usr/bin/docker on the execution node'
    export DOCKER_HOST=unix:///var/run/docker.sock
    engine=$(docker version -f '{{.Server.Version}}') || die 'Start the local Docker Engine'
    [[ $engine =~ ^([0-9]+)\. && ${BASH_REMATCH[1]} -ge 28 ]] || die 'Docker Engine 28+ required. Existing Docker left unchanged'
    if docker info -f '{{json .SecurityOptions}}' | grep -Eq 'rootless|userns'; then
        die 'A dedicated Docker host without user namespace remapping is required'
    fi
else
    command -v kubectl >/dev/null || die 'Install kubectl for the PVC helper'
fi

if [[ -f $tmp/server.cred ]]; then
    # Pull missing bases through the daemon before BuildKit resolves FROM.
    for ref in debian:trixie-slim opensandbox/{server,execd,egress}:release-1.3.1; do
        docker image inspect "$ref" >/dev/null 2>&1 || docker pull "$ref"
    done
    mkdir "$tmp/egress"
    cp "$tmp/opscairn-egress" "$tmp/egress/"
    cp "$tmp/Dockerfile.egress" "$tmp/egress/Dockerfile"
    docker build --network=none --pull=false --tag "127.0.0.1:1/opscairn-egress:$version" "$tmp/egress"
    docker image inspect "127.0.0.1:1/opscairn-egress:$version" >/dev/null
    # Only the release Dockerfile is a build input. Never send config or keys.
    local_image="127.0.0.1:1/opscairn-workspace:$version"
    apt_mirror=$(python3 -I -c 'import json,sys; print(json.load(sys.stdin).get("apt_mirror", ""))' < "$tmp/deployment.json")
    build_options=()
    if [[ -n $apt_mirror ]]; then
        build_options+=(--build-arg "APT_MIRROR=$apt_mirror")
        if [[ $apt_mirror == https://* ]]; then
            ca=/etc/ssl/certs/ca-certificates.crt
            [[ -s $ca ]] || die "HTTPS mirrors require a CA bundle at $ca"
            build_options+=(--secret "id=apt_ca,src=$ca")
        fi
    fi
    docker build --pull=false --tag "$local_image" "${build_options[@]}" - < "$tmp/Dockerfile"
    docker image inspect "$local_image" >/dev/null || die 'Build must load the image into the local Docker Engine'
else
    python3 -I "$tmp/configure.py" check "$tmp/config.json"
fi

if ! id "$unit" >/dev/null 2>&1; then
    useradd --system --user-group --home-dir "$state" --no-create-home --shell /usr/sbin/nologin "$unit"
elif [[ -z $previous ]]; then
    die 'Refusing to reuse an existing service account'
fi
[[ $(id -u "$unit") != 0 && $(id -Gn "$unit") == "$unit" ]] || die 'Unexpected connector account privileges'
install -d -m 0755 "$lib"
install -d -m 0750 -o root -g "$unit" "$etc"
install -d -m 0700 -o "$unit" -g "$unit" "$state"
install -d -m 0700 -o root -g root /var/lib/opscairn-sandbox-volumes
install -m 0755 "$tmp/opscairn-sandbox" "$lib/opscairn-sandbox"
install -m 0644 "$tmp/volume-helper.py" "$tmp/LICENSE" "$tmp/THIRD-PARTY-NOTICES.txt" "$lib/"
install -m 0600 "$tmp/deployment.json" "$etc/"
# Install verified ciphertext before retiring the legacy inline key.
install -m 0600 "$tmp/opensandbox.cred" "$etc/opensandbox.cred.new"
mv -f "$etc/opensandbox.cred.new" "$etc/opensandbox.cred"
install -m 0640 -g "$unit" "$tmp/config.json" "$etc/config.json.new"
if [[ -z $previous ]]; then
    # Keep a failed initial installation recoverable with --upgrade.
    mv -f "$etc/config.json.new" "$etc/config.json"
fi
if [[ -n $kubeconfig ]]; then
    install -m 0600 "$kubeconfig" "$etc/kubeconfig"
fi

if [[ -f $tmp/server.cred ]]; then
    install -m 0600 "$tmp/server.cred" "$etc/server.cred.new"
    mv -f "$etc/server.cred.new" "$etc/server.cred"
    install -d -m 0700 /var/lib/opscairn-opensandbox
    cat >"$tmp/opscairn-opensandbox.service" <<'EOF'
[Unit]
Description=OpsCairn OpenSandbox Server
Requires=docker.service
After=docker.service

[Service]
LoadCredentialEncrypted=server.toml:/etc/opscairn-sandbox/server.cred
RuntimeDirectory=opscairn-opensandbox
RuntimeDirectoryMode=0700
UMask=0077
# The Docker daemon cannot see the unit's private credential mount.
ExecStartPre=/usr/bin/install -m 0600 %d/server.toml /run/opscairn-opensandbox/server.toml
ExecStart=/usr/bin/docker --host=unix:///var/run/docker.sock run --pull=never --rm --name opscairn-opensandbox --network host \
    --mount type=bind,src=/var/run/docker.sock,dst=/var/run/docker.sock \
    --mount type=bind,src=/run/opscairn-opensandbox/server.toml,dst=/etc/opensandbox/config.toml,readonly \
    --mount type=bind,src=/var/lib/opscairn-opensandbox,dst=/root/.opensandbox \
    opensandbox/server:release-1.3.1
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
EOF
    install -m 0644 "$tmp/opscairn-opensandbox.service" "$system/"
    systemctl daemon-reload
    systemctl enable opscairn-opensandbox
    systemctl restart opscairn-opensandbox
    python3 -I "$tmp/configure.py" check "$tmp/config.json"
    # Only the old managed installation wrote a persistent plaintext TOML.
    if [[ -n $previous ]]; then
        rm -f -- "$etc/server.toml"
    fi
fi

cat >"$tmp/$unit-volume.socket" <<'EOF'
[Unit]
Description=OpsCairn workspace volume requests

[Socket]
ListenStream=/run/opscairn-sandbox-volume.sock
SocketGroup=opscairn-sandbox
SocketMode=0660
Accept=yes
TriggerLimitIntervalSec=0

[Install]
WantedBy=sockets.target
EOF

cat >"$tmp/$unit-volume@.service" <<EOF
[Unit]
Description=OpsCairn workspace volume operation

[Service]
ExecStart=/usr/bin/python3 -I $lib/volume-helper.py $args
Environment=KUBECONFIG=$etc/kubeconfig
Environment=DOCKER_HOST=unix:///var/run/docker.sock
StandardInput=socket
StandardOutput=socket
StandardError=journal
UMask=0077
RuntimeMaxSec=3min
EOF

cat >"$tmp/$unit.service" <<'EOF'
[Unit]
Description=OpsCairn Sandbox Connector
After=network-online.target opscairn-sandbox-volume.socket
Wants=network-online.target
Requires=opscairn-sandbox-volume.socket

[Service]
User=opscairn-sandbox
Group=opscairn-sandbox
LoadCredentialEncrypted=opensandbox.key:/etc/opscairn-sandbox/opensandbox.cred
ExecStart=/usr/local/lib/opscairn-sandbox/opscairn-sandbox -config /etc/opscairn-sandbox/config.json
Restart=always
RestartSec=5
UMask=0077
NoNewPrivileges=yes
PrivateTmp=yes
PrivateDevices=yes
ProtectHome=yes
ProtectSystem=strict
ReadWritePaths=/var/lib/opscairn-sandbox
InaccessiblePaths=-/var/run/docker.sock -/run/docker.sock
# net.InterfaceAddrs reads the node's addresses via rtnetlink.
RestrictAddressFamilies=AF_UNIX AF_INET AF_INET6 AF_NETLINK
CapabilityBoundingSet=

[Install]
WantedBy=multi-user.target
EOF

install -m 0644 "$tmp/$unit.service" "$tmp/$unit-volume.socket" "$tmp/$unit-volume@.service" "$system/"
systemctl daemon-reload
systemctl enable --now "$unit-volume.socket"
systemctl enable "$unit"
activate_connector
touch "$tmp/restarted"
systemctl restart "$unit"
for ((i=0; i<90; i++)); do
    if [[ -s $state/identity.json && $state/connected -nt $tmp/restarted ]] && systemctl is-active --quiet "$unit"; then
        printf 'Sandbox Connector %s connected\n' "$version"
        exit 0
    fi
    sleep 1
done
die 'Connector did not connect. Check journalctl -u opscairn-sandbox and rerun with --upgrade'
