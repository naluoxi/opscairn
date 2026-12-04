# Contributing to OpsCairn

[简体中文](docs/zh-CN/contributing.md)

Bug reports, fixes and documentation improvements are welcome.

## Reporting a bug

Please include:

- the Panel image tag (for example `v0.1.0`) and the Agent version shown on the host's **Agent** tab;
- the host's operating system and how it is connected (Agent or SSH);
- what you did, what you expected and what happened instead;
- the relevant lines from the log or tool call, with passwords, tokens and internal addresses removed.

Report security issues privately as described in [SECURITY.md](SECURITY.md), not in a public issue.

## Repository layout

| Path | Contents |
| --- | --- |
| `controlplane/` | The Panel: HTTP API, authentication and grants, the AI runtime and its tools, memory, storage and the Agent gRPC server |
| `agent/` | The Agent: metrics, terminals, files, Docker, SMART and personal space mounts |
| `proto/` | The gRPC protocol shared by the Panel and the Agent |
| `web/` | The Vue 3 and TypeScript console, including translations |
| `deploy/` | The Panel Dockerfile, Compose files and guacd patches |
| `scripts/ci/` | Build, packaging and CI scripts |

## Development setup

You need Go 1.27 (see [go.work](go.work)), Node.js 22 with pnpm 10.18.3, and Docker for the development database.

1. Start PostgreSQL:

   ```sh
   docker compose -f deploy/compose.dev.yaml up -d postgres
   ```

2. Copy `config.example.yaml` to `config.yaml` and set `database.sslmode` to `disable`. Create `.env` next to it:

   ```sh
   printf 'DATABASE_PASSWORD=opscairn-dev-only\nCREDENTIALS_MASTER_KEY=%s\n' \
     "$(go run ./controlplane/cmd/controlplane credential-key)" > .env
   ```

3. Run the Panel with `make run`. It listens on `http://127.0.0.1:8080` and prints the initial `admin` password on the first start.
4. Run the console with hot reload:

   ```sh
   cd web && pnpm install && pnpm dev
   ```

   Open `http://localhost:5173`. API and WebSocket requests are proxied to the Panel.

5. To connect an Agent, create a host and build the Agent:

   ```sh
   go run ./controlplane/cmd/controlplane host add --name dev-host
   go build -o dist/opscairn-agent ./agent/cmd/agent
   ```

   Save the CA certificate that `host add` prints as `controlplane-ca.pem`, then run the printed command with `dist/opscairn-agent`.

Installing Agents from the console's **Agent** tab needs packaged Agent builds, so it works in the Docker image and in `make ci-build` output but not with `make run`.

## Checks

```sh
make fmt-check vet test
make web-build
```

Database tests run when `OPSCAIRN_TEST_DSN` points to a disposable PostgreSQL database. Web test suites run with `pnpm run test:<name>`; [web/package.json](web/package.json) lists them.

The full CI check needs Linux on x86-64 and a non-root user. It downloads pinned tools, starts a temporary PostgreSQL and builds the release artifacts:

```sh
python3 scripts/ci/tools.py --output /tmp/opscairn-tools.env
. /tmp/opscairn-tools.env
scripts/ci/with-postgres.sh make ci-verify
```

## Pull requests

- Keep each pull request to one change, and describe what users will notice.
- List the checks you ran and any platform you could not test.
- Add before and after screenshots for interface changes.
- New interface text needs translations for all nine languages in `web/src/i18n/`. `pnpm run test:i18n` checks that none are missing.
- Update both the English and Chinese docs when behavior changes.
