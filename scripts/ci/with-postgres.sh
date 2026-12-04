#!/usr/bin/env bash
set -euo pipefail
: "${OPSCAIRN_PG_BIN:?run scripts/ci/tools.py first}"
if [[ $(id -u) == 0 || $# == 0 ]]; then
  echo 'Run as an unprivileged user and provide a command' >&2
  exit 1
fi
command_pid=
runtime=$(mktemp -d "${TMPDIR:-/tmp}/opscairn-ci-pg.XXXXXXXX")
cleanup() {
  if [[ -n "$command_pid" ]]; then
    kill -TERM -- "-$command_pid" 2>/dev/null || true
  fi
  if [[ -f "$runtime/data/postmaster.pid" ]]; then
    "$OPSCAIRN_PG_BIN/pg_ctl" -D "$runtime/data" -m immediate -w stop >/dev/null || return 1
  fi
  rm -rf -- "$runtime"
}
trap cleanup EXIT
trap 'exit 130' INT
trap 'exit 143' TERM
password=$(openssl rand -hex 24)
printf '%s\n' "$password" > "$runtime/password"
"$OPSCAIRN_PG_BIN/initdb" -D "$runtime/data" -U opscairn_ci --pwfile="$runtime/password" \
  --auth-local=scram-sha-256 --auth-host=scram-sha-256 --locale=C --encoding=UTF8 > "$runtime/initdb.log"
port=$(python3 - <<'PY'
import socket
with socket.socket() as sock:
    sock.bind(('127.0.0.1', 0))
    print(sock.getsockname()[1])
PY
)
openssl req -x509 -newkey rsa:2048 -nodes -days 1 -subj /CN=localhost \
  -addext 'subjectAltName=DNS:localhost,IP:127.0.0.1' \
  -keyout "$runtime/data/server.key" -out "$runtime/data/server.crt" > /dev/null 2>&1
chmod 600 "$runtime/data/server.key"
cat >> "$runtime/data/postgresql.conf" <<EOF
listen_addresses = '127.0.0.1'
port = $port
unix_socket_directories = '$runtime'
ssl = on
shared_buffers = '32MB'
max_connections = 100
jit = off
EOF
"$OPSCAIRN_PG_BIN/pg_ctl" -D "$runtime/data" -l "$runtime/postgres.log" -w start > /dev/null
unset PGSERVICE PGSERVICEFILE PGOPTIONS PGPASSFILE PGDATABASE
export PGPASSWORD="$password"
export PGHOST=127.0.0.1 PGPORT="$port" PGUSER=opscairn_ci PGSSLMODE=require
"$OPSCAIRN_PG_BIN/createdb" opscairn_ci
"$OPSCAIRN_PG_BIN/createdb" opscairn_workspace
export PGDATABASE=opscairn_ci PGCONNECT_TIMEOUT=5
export OPSCAIRN_TEST_DSN="postgres://opscairn_ci:$password@127.0.0.1:$port/opscairn_ci?sslmode=require"
export OPSCAIRN_DATABASE_TEST_DSN="postgres://opscairn_ci:$password@127.0.0.1:$port/opscairn_workspace?sslmode=require"
export OPSCAIRN_CI=1
unset OPSCAIRN_TEST_AGENT_BINARY OPSCAIRN_TEST_AGENT_HOST \
  OPSCAIRN_TERMINAL_AGENT OPSCAIRN_TERMINAL_WS OPSCAIRN_TERMINAL_COOKIE \
  OPSCAIRN_TEST_SSH_HOST OPSCAIRN_TEST_SSH_KEY OPSCAIRN_TEST_SSH_FINGERPRINT \
  OPSCAIRN_DEEPSEEK_LIVE_KEY_FILE
printf 'Temporary PostgreSQL 17.11 ready (loopback, isolated data directory, TLS)\n'
# A separate process group lets cancellation reach make/go and their children,
# while wait allows the shell's TERM trap to run immediately.
setsid "$@" &
command_pid=$!
wait "$command_pid"
command_pid=
