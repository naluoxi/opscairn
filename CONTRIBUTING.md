# Contributing to OpsCairn

[简体中文](docs/zh-CN/contributing.md)

Bug reports, fixes and documentation improvements are welcome.

## Reporting a bug

Please include:

- the Panel image tag (for example `v0.4.0`) and the Agent version shown on the host's **Agent** tab;
- the host's operating system and how it is connected (Agent or SSH);
- what you did, what you expected and what happened instead;
- the relevant lines from the log or tool call, with passwords, tokens and internal addresses removed.

Report security issues privately as described in [SECURITY.md](SECURITY.md), not in a public issue.

## Repository layout

| Path | Contents |
| --- | --- |
| `controlplane/` | The Panel: HTTP API, authentication and grants, the AI runtime and its tools, memory, storage and the Agent gRPC server |
| `agent/` | The Agent: metrics, terminals, files, Docker, SMART and personal space mounts |
| `sandbox/` | Optional Linux Sandbox Connector and volume helper for [AI Workspace](docs/ai-workspace.md) |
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

The **Agent** tab needs a Panel built with an embedded Agent manifest. For development, `make ci-build` places the matching archives in `dist/agent-assets/`. Copy the target archive to the Agent host and set `OPSCAIRN_AGENT_DIR` to its absolute parent directory for the installer process, including when using sudo. A plain `make run` has no embedded manifest.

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

## Publishing Agent packages and installers

Build from a clean checkout of the release tag. Supply its full commit and exact version when pushing the multi-platform Panel image. For example, with GHCR authentication and a builder configured for both architectures, run

```sh
tag=v0.4.0
git switch --detach "$tag"
docker buildx build --platform linux/amd64,linux/arm64 --push \
  --build-arg SOURCE_REVISION="$(git rev-parse HEAD)" --build-arg RELEASE_VERSION="$tag" \
  -f deploy/Dockerfile -t "ghcr.io/naluoxi/opscairn:$tag" .
```

The Dockerfile packages the seven Agents, renders the four installers, and embeds their package manifest into the Panel. The runtime image contains a small SHA-256 list for release verification. The archives and rendered scripts stay in the build stage.

After the image is available, create a draft release and dispatch **Agent release assets** on that tag. The workflow exports the `agent-release` stage from the tagged commit. It checks the tag, commit and hashes of the manifest, packages and scripts against both published Panel images before uploading any files. A mismatch stops publication. Check the build inputs and toolchain before retrying. Existing assets must match byte for byte.

The same export includes separate `sandbox/` archives for Linux amd64 and arm64. Each contains a Connector, volume helper, installer configuration code, Workspace Dockerfile and notices. `make sandbox-assets` also produces them locally in `dist/sandbox/` with a versioned installer that checks each archive digest. The Panel has no Connector binary or Workspace image.

Before publishing, verify all 14 files in the draft. Expect seven Agent archives, `install.sh`, `install-macos.sh`, `install.ps1`, `update.ps1`, two Linux Sandbox archives (amd64 and arm64) and `install-sandbox.sh`. This order also works for immutable releases. The workflow runs on release publication too, unless the triggering token suppresses workflow events. Keep all 14 files available for installation and future cache misses.

To inspect the same export locally, use the same build arguments with `--target agent-release --output type=local,dest=dist/export` and omit `--platform`, `--push` and `-t`. Leave `RELEASE_VERSION` unset for development.
