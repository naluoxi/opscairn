# Inspect a host or alert

Start with `asset_list`. Follow `next_offset` only as needed. Select by ID after checking the host name and Agent status. The list can be partial, including when new permissions have just been revoked.

- Use `asset_get_metrics` for the latest sample. With `asset_get_metric_history`, choose a bounded window in minutes and compare sample counts, averages and peaks. Check timestamps, units and gaps before drawing conclusions. Missing data is unknown.
- Use `asset_docker_read` for current container state and configured health. Page through the list or use a complete container ID. Check stale flags, collection errors and truncation. Running status alone does not establish application health.
- Use `asset_smart_read` to inspect cached disk readings. Select an exact returned device ID for `asset_smart_history`. Distinguish disabled collection, absent samples, stale readings and an explicit health failure. These tools neither start a test nor wake disks. A filtered virtual disk may have no SMART history.
- Use `alert_get_context` with the event ID supplied by the user or the Panel. Check the phase, threshold, recovery rules, sample time and evidence limits. Follow the returned SMART cursor only for that incident. Compare nearby history with current metrics. A historical firing event does not establish that the condition still holds.

If the user requested diagnosis only, report evidence and recommended checks without applying changes.
