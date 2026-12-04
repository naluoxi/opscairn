# TODO

Items on this list have no fixed release schedule.

## Follow-up work

- [ ] **Monitoring history storage.** High-frequency samples repeat full host details. Keep one complete latest snapshot per host and retain the historical values that charts and alerts use, while preserving access to existing history, the live sampling rate and the resolution of the last 24 hours.
- [ ] **Long-range history queries.** Reduce repeated aggregation in 30-day history views. Benchmark the public node view and the signed-in host view separately on the same data before and after the change, preserving the existing statistics, gaps and recorded zeros.
- [ ] **Wallpaper caching.** Reuse unchanged wallpaper images across refreshes and navigation on public and signed-in pages, on desktop and mobile. Show replacements and deletions on the next refresh, and keep cached private images scoped to their account.
- [ ] **Alert investigations.** Show the alert context and initial analysis first. Run further diagnostics, including shell commands, only when an operator chooses **Continue troubleshooting**, under the existing permissions and approval rules.
- [ ] **JDBC diagnostics.** The workspace can label MySQL and MariaDB permission errors as Oracle errors. Show the originating database's error code and SQLSTATE while preserving its access decision.
- [ ] **Agent removal.** Uninstalling an Agent on macOS or Windows currently requires manual cleanup. Provide documented uninstallers that remove only the services and files installed by the Agent.

## Under consideration

- [ ] A `/goal` command to set an objective for an AI conversation.
- [ ] General-purpose tasks for tracking work across multiple steps.
- [ ] A Linux ARM64 Docker image for running the Panel on ARM hosts.
- [ ] Let public monitoring page owners choose whether to show node locations and country flags.
