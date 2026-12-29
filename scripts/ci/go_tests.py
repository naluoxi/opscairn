"""Run the uncached race suite, with independent PostgreSQL databases for each API process."""
from concurrent.futures import ThreadPoolExecutor
from contextlib import ExitStack
import json
import os
from pathlib import Path
import re
import subprocess
import tempfile
import time
from urllib.parse import parse_qs, unquote, urlsplit
from uuid import uuid4

API = "github.com/naluoxi/opscairn/controlplane/internal/api"
GATEWAY = "github.com/naluoxi/opscairn/controlplane/internal/gateway"
RACE_TEST = ["go", "test", "-race", "-count=1", "-timeout=15m"]
WORKSPACE_TEST = "TestDatabaseWorkspace"


def partition(names):
    if len(names) != len(set(names)) or WORKSPACE_TEST not in names:
        raise ValueError("Missing workspace test or duplicate API test names")
    others = sorted(set(names) - {WORKSPACE_TEST})
    return [[WORKSPACE_TEST], others[::2], others[1::2]]


def disposable_databases():
    bases = {}
    for key, name in (("OPSCAIRN_TEST_DSN", "opscairn_ci"),
                      ("OPSCAIRN_DATABASE_TEST_DSN", "opscairn_workspace")):
        base = urlsplit(os.environ[key])
        if (base.hostname not in ("127.0.0.1", "localhost") or base.path != "/" + name
                or base.username != "opscairn_ci" or parse_qs(base.query).get("sslmode") != ["require"]):
            raise ValueError(f"{key} must use the disposable loopback TLS cluster")
        bases[key] = base
    return bases


def run_shard(number, names, binary, databases):
    if not names:
        return
    start = time.monotonic()
    env = os.environ.copy()
    pg_bin = Path(env["OPSCAIRN_PG_BIN"])
    suffix = uuid4().hex[:12]
    with ExitStack() as cleanup:
        for key, base in databases.items():
            # Provision through the validated endpoint
            # without passing passwords in argv or inheriting other libpq settings.
            database = f"{base.path[1:]}_{suffix}"
            admin = {k: v for k, v in env.items() if not k.startswith("PG")}
            admin.update(PGHOST=base.hostname, PGPORT=str(base.port or 5432),
                         PGUSER=base.username, PGPASSWORD=unquote(base.password or ""), PGSSLMODE="require")
            args = ["--no-password", "--maintenance-db", base.path[1:], database]
            subprocess.run([pg_bin / "createdb", *args], env=admin, check=True)
            cleanup.callback(subprocess.run, [pg_bin / "dropdb", *args], env=admin, check=True)
            env[key] = base._replace(path="/" + database).geturl()

        pattern = "^(" + "|".join(map(re.escape, names)) + ")$"
        result = subprocess.run(
            ["go", "tool", "test2json", binary, "-test.v=test2json", "-test.count=1",
             "-test.timeout=15m", "-test.run=" + pattern],
            cwd="controlplane/internal/api", env=env, stdout=subprocess.PIPE,
        )
        events = [json.loads(line) for line in result.stdout.splitlines()]
        finished = [e for e in events if e["Action"] in ("pass", "skip")
                    and e.get("Test") and "/" not in e["Test"]]
        skipped = [e["Test"] for e in finished if e["Action"] == "skip"]
        if (result.returncode or sorted(e["Test"] for e in finished) != sorted(names)
                or WORKSPACE_TEST in skipped):
            print("".join(e.get("Output", "") for e in events), flush=True)
            raise RuntimeError(f"API shard {number} failed or did not run its complete inventory")
        print(f"API shard {number}: {len(finished) - len(skipped)} passed, {len(skipped)} skipped, "
              f"{time.monotonic() - start:.1f}s", flush=True)


def main():
    databases = disposable_databases()
    packages = subprocess.check_output(
        ["go", "list", "./proto/...", "./controlplane/...", "./agent/...", "./sandbox/..."], text=True,
    ).split()
    packages.remove(API)
    packages.remove(GATEWAY)
    # This package checks SSH replies with a real 40 ms deadline.
    subprocess.run([*RACE_TEST, GATEWAY], check=True)
    # Respect GOTMPDIR on runners where /tmp is mounted noexec.
    with (tempfile.TemporaryDirectory(dir=os.getenv("GOTMPDIR") or None) as temporary,
          ThreadPoolExecutor(max_workers=4) as pool):
        others = pool.submit(subprocess.run, [*RACE_TEST, *packages], check=True)
        binary = Path(temporary).resolve() / "api.test"
        subprocess.run(["go", "test", "-race", "-c", "-o", binary, API], check=True)
        # Benchmarks are opt-in. Plain go test includes runnable examples and fuzz seeds.
        names = subprocess.check_output(
            [binary, "-test.list", "^(Test|Example|Fuzz)"], cwd="controlplane/internal/api", text=True,
        ).splitlines()
        shards = [pool.submit(run_shard, i, group, binary, databases)
                  for i, group in enumerate(partition(names), start=1)]
        for job in [others, *shards]:
            job.result()


if __name__ == "__main__":
    main()
