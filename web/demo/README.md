# OpsCairn interactive demo

The toolbar shows the first eight characters of the Git commit used to build the demo. Hover over it for the full hash. Simulated Agents report the same short hash. Without a Git checkout the build uses `CF_PAGES_COMMIT_SHA` or `SOURCE_REVISION` (a full commit hash), falling back to `local`.

The separate Vite entry loads the Vue console from the same checkout. It installs a browser-local Axios adapter, Fetch responses for streaming APIs, and an in-memory WebSocket implementation before importing the console.

The Demo Vite configuration substitutes `src/consoleRuntime.ts` and `src/utils/transportAdapter.ts`. The runtime substitution supplies the optional banner, suggestions and monitoring links, plus a route allowlist and presentation defaults. `ConsoleContextLink` and the host connection buttons use the runtime's navigation behavior so Demo workspaces and conversations keep their browser-local state. The regular configuration keeps the product's native new-tab behavior, Axios defaults and existing auth guards.

## Try asset ordering

1. In **Assets**, select **App & reporting** and drag `bookshop-reports` above `bookshop-web`. You can also focus the row handle and press the up or down arrow key.
2. Open **Dashboard**. The new order applies within each connection status, with offline hosts last. Hosts outside the selected group keep their slots in the asset list.
3. Open **Explore → Web terminal**. The resource tree follows the same order within each group and shows only hosts with available connections. The demo terminal runs in the browser and never opens a real SSH connection.
4. Use **Reset** or reload the page to restore the original order.

## Develop and preview

From the product checkout:

```sh
cd web
corepack pnpm install --frozen-lockfile
OPSCAIRN_WEBSITE_URL=http://127.0.0.1:4326 corepack pnpm run build:demo
corepack pnpm run preview:demo
```

The built demo is at http://127.0.0.1:4176. For continuous local rebuilds use the same website origin with `corepack pnpm run dev:demo` in a separate terminal. The preview serves the built files. Reload after a rebuild.

From the website checkout:

```sh
npm ci
PUBLIC_OPSCAIRN_DEMO_URL=http://127.0.0.1:4176 npm run build
npm run preview -- --host 127.0.0.1 --port 4326
```

The site emits its demo link when `PUBLIC_OPSCAIRN_DEMO_URL` is set. It supplies the page language to the console. The demo adds its return link when `OPSCAIRN_WEBSITE_URL` is set to the website origin.

## Browser acceptance

Run `corepack pnpm exec playwright install chromium` once. After `build:demo`, run `corepack pnpm run test:demo:browser` from `web/` to serve the built files and run both browser suites. This is the standalone CI entry point. With the separate website and Demo previews running, run `node tests/demo-browser.mjs` to include the bilingual homepage entry and return link. `node tests/demo-ai-browser.mjs` runs the five scenarios in both languages. The suites accept `OPSCAIRN_CHROMIUM` for a local Chrome binary and `OPSCAIRN_DEMO_TEST_SCREENSHOTS` for screenshots.

The preset AI workflows in `aiScenarios.ts` follow the current checkout's tool contracts. The worker and cache logs use the read-only file tool with simulated log mirrors. Host-file reads and restarts require the same Agent terminal grant as the Demo terminal. SQL uses the database workspace's committed data. An approved restart runs against the same in-memory container as Docker management, then checks the container state and new log entries.

Choose **Create a workspace report** to try a conversation-scoped CSV export. Approve writing the sample file, inspect the read and search results, and approve attaching it to the chat. The browser simulates the fixed command without running a shell. Downloads use the exported snapshot, and neither files nor conversations leave the browser.

The PR workflow `demo-verify.yml` runs the standalone browser checks for changes to frontend, fixture, API or build inputs. It also builds and inspects the product image using the regular Dockerfile. The regular frontend build checks the Rollup graph and the generated files before the Panel packages the console.

## Static hosting

Use a separate Cloudflare Pages project with `web` as its root directory and `dist-demo` as the build output. Use Node 22, `corepack pnpm install --frozen-lockfile && corepack pnpm run build:demo` as the build command, and set `OPSCAIRN_WEBSITE_URL` to the website origin. Keep the generated license files and `_headers` in the output. Pages uses its static SPA fallback for Vue Router deep links when the output has no top-level `404.html`. HTML revalidates between visits and hashed `/assets/*` files use immutable caching. The generated policy denies business connections and framing.

Set `PUBLIC_OPSCAIRN_DEMO_URL` in the website project to the resulting Demo origin. Build and publish the website's Astro output independently. The Demo entry rejects unmatched HTTP and WebSocket routes in the browser, and the HTML carries the connection policy for static previews. `wrangler pages dev dist-demo` can verify the response headers and deep links locally without publishing.

## Keep the demo in sync

1. Check the real console API types, handlers and acceptance tests for changes. Update the corresponding mock in `demo/` and shared wire fixtures in `fixtures/`.
2. Build both targets. Verify the Demo only emits in `dist-demo/`, and that the regular `dist/` build and sign-in work through the product entry.
3. Run the static browser acceptance with the new preview build before changing the website's deployment URL.

Business data is held in one document's memory. The Demo's links keep the same browser document across workspaces. Refresh or reset restores bookshop data. The chosen language is a browser preference. Management pages use the product’s light appearance. Operations workspaces use its dark appearance, including the docked panels and editors.
