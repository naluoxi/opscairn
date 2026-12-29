#!/usr/bin/env bash
set -euo pipefail
: "${OPSCAIRN_TEST_DSN:?CI requires a temporary PostgreSQL DSN}"
: "${OPSCAIRN_DATABASE_TEST_DSN:?CI requires a separate workspace target}"
: "${OPSCAIRN_PG_BIN:?CI requires pinned PostgreSQL client tools}"
unset OPSCAIRN_TEST_AGENT_BINARY OPSCAIRN_TEST_AGENT_HOST \
  OPSCAIRN_TERMINAL_AGENT OPSCAIRN_TERMINAL_WS OPSCAIRN_TERMINAL_COOKIE \
  OPSCAIRN_TEST_SSH_HOST OPSCAIRN_TEST_SSH_KEY OPSCAIRN_TEST_SSH_FINGERPRINT \
  OPSCAIRN_DEEPSEEK_LIVE_KEY_FILE
export GOFLAGS=-mod=readonly
export OPSCAIRN_CI=1
export OPSCAIRN_CI_REPORT_DIR="$PWD/work/ci-reports"
rm -rf -- "$OPSCAIRN_CI_REPORT_DIR"
# A failed rerun must not leave a previous verification stamp usable.
rm -f -- dist/COMMIT
SOURCE_REVISION=${SOURCE_REVISION-$(git rev-parse --verify HEAD)}
if [[ ! $SOURCE_REVISION =~ ^[0-9a-f]{40}$ ]]; then
  echo 'SOURCE_REVISION must be a full 40-character Git SHA' >&2
  exit 1
fi
export SOURCE_REVISION
# Comparison failures remain in the job log, without persistent Actions artifacts.
report_failure() {
  local result=$?
  if [[ $result != 0 && -d "$OPSCAIRN_CI_REPORT_DIR" ]]; then
    for report in "$OPSCAIRN_CI_REPORT_DIR"/*.sql; do
      [[ -f "$report" ]] || continue
      printf '\n--- %s ---\n' "$(basename "$report")"
      cat "$report"
    done
  fi
}
trap report_failure EXIT
bash -n deploy/install-sandbox.sh
python3 -m unittest discover -s scripts/ci -p 'test_*.py'
python3 -m unittest discover -s sandbox -p 'test_*.py'
python3 scripts/ci/web_assets.py --clean
make fmt-check vet
# No test cache: migration/schema and other database tests must actually run.
TIMEFORMAT='Go race suite: %3R s elapsed, %3U s user, %3S s system'
time python3 scripts/ci/go_tests.py
git diff --exit-code -- go.work go.work.sum proto/go.mod proto/go.sum \
  controlplane/go.mod controlplane/go.sum agent/go.mod agent/go.sum sandbox/go.mod sandbox/go.sum
# Artifacts are built only after verification of this exact checkout succeeds.
TIMEFORMAT='Artifact build: %3R s elapsed, %3U s user, %3S s system'
time make ci-build
TIMEFORMAT='Frontend tests: %3R s elapsed, %3U s user, %3S s system'
time pnpm --dir web exec node --test --test-concurrency=2 \
  tests/i18n.mjs tests/router.mjs tests/dialogs.mjs tests/audit-presentation.mjs \
  tests/file-permissions.mjs tests/file-management.mjs tests/file-clipboard.mjs \
  tests/capacity.mjs tests/public-monitor.mjs tests/dashboard-traffic.mjs tests/alerts.mjs tests/account-agent.mjs \
  tests/appearance.mjs tests/memory.mjs tests/database-csv.mjs \
  tests/database-grid.mjs tests/database-insert.mjs tests/sql-completion.mjs \
  tests/sql-formatting.mjs tests/ai-activity.mjs tests/ai-file-diff.mjs \
  tests/ai-file-diff-lines.mjs tests/ai-approval.mjs tests/ai-tool-presentation.mjs \
  tests/ai-chat-lifecycle.mjs tests/ai-file-undo.mjs tests/workspace-context.mjs \
  tests/workspace-panels.mjs tests/ai-reasoning.mjs tests/outbound-proxy.mjs
git diff --exit-code -- web/package.json web/pnpm-lock.yaml
printf '%s\n' "$SOURCE_REVISION" > dist/COMMIT
