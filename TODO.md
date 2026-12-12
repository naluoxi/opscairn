# TODO

Items on this list have no fixed release schedule.

## Follow-up work

- [x] **Monitoring history storage.** Keep complete host details in the latest snapshot and store numeric samples and rollups for charts and alerts. Existing history remains accessible at the original sampling rate and retention resolutions.
- [ ] **Long-range history queries.** Reduce repeated aggregation in 30-day history views. Benchmark the public node view and the signed-in host view separately on the same data before and after the change, preserving the existing statistics, gaps and recorded zeros.
- [x] **Wallpaper caching.** Reuse public wallpapers directly from the browser cache on desktop and mobile. Revalidate personal wallpapers and admin previews with the server before reusing cached images. Show replacements and deletions on the next refresh.
- [ ] **Alert investigations.** Show the alert context and initial analysis first. Run further diagnostics, including shell commands, only when an operator chooses **Continue troubleshooting**, under the existing permissions and approval rules.
- [ ] **JDBC diagnostics.** The workspace can label MySQL and MariaDB permission errors as Oracle errors. Show the originating database's error code and SQLSTATE while preserving its access decision.
- [ ] **Agent removal.** Uninstalling an Agent on macOS or Windows currently requires manual cleanup. Provide documented uninstallers that remove only the services and files installed by the Agent.

## Under consideration

- [ ] A `/goal` command to set an objective for an AI conversation.
- [ ] General-purpose tasks for tracking work across multiple steps.
- [ ] A Linux ARM64 Docker image for running the Panel on ARM hosts.
- [ ] Let public monitoring page owners choose whether to show node locations and country flags.
