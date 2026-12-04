package aichat

import (
	"encoding/json"

	"github.com/naluoxi/opscairn/controlplane/internal/aitools"
)

const inventoryToolVersion = 9

const inventoryToolPrompt = `# Docker and SMART inspection
Use asset_list to discover authorized assets, then asset_docker_read for current container state and configured health. The asset's Docker view permission is required; there is no per-container ACL in this version. Cached summaries retain their actual sample time and may be stale. Missing, denied, unavailable and offline are not empty or stopped. These tools never return logs, environment variables, credentials or full inspect, and never control containers. The Agent's Docker socket itself remains highly privileged; these structured query boundaries do not sandbox Shell.
Use asset_smart_read and asset_smart_history for stored disk facts. They do not refresh hardware, wake disks or start self-tests. Preserve sample/expiry timestamps, separate temperature freshness, gaps and unknown values; do not claim a live check from cached data. Old samples are not proof of current health or recovery. Obtain device IDs from tool results, never guess a device on another asset. All queries use current user permissions and bounded pages. A truncated page is incomplete; follow its cursor or offset when needed.`

func inventoryDefinitions() []aitools.Definition {
	return []aitools.Definition{
		{
			Name:        "asset_docker_read",
			Description: "Read current Docker container names, exact IDs, state and configured health for one authorized asset using its existing Agent. Requires asset Docker view permission. Omit container_id for a bounded list, or pass an exact 64-character container ID from that asset for one container. Return actual sampled_at, expires_at, stale, code, known_count/count_truncated, containers and next_offset; unknown or offline is not an empty Engine. No logs, env, credentials, full inspect or mutations. offset defaults to 0; limit defaults to 25, maximum 50. Request only when current Docker facts are needed; asset_list uses cached summaries without contacting the Engine.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string"},"container_id":{"type":"string","pattern":"^[a-f0-9]{64}$"},"offset":{"type":"integer","minimum":0,"maximum":10000},"limit":{"type":"integer","minimum":1,"maximum":50}},"required":["host_id"],"additionalProperties":false}`),
		},
		{
			Name:        "asset_smart_read",
			Description: "Read the control plane's cached SMART numeric facts for an authorized asset, optionally one exact device_id from that asset. No Agent read, new collection, disk wake-up, raw output or self-test is performed. Return device IDs, health, status/code, exact metric strings, actual full/temperature sample and expiry times, stale flags and collection/Agent availability. Full metrics and health use sampled_at; temperature alone uses temperature_at. Never substitute the temperature timestamp for the full sample time. Offline, missing and expired remain explicit; do not interpret them as healthy or zero. Excludes paths, serials and free-form diagnostics. offset defaults to 0; limit defaults to 5, maximum 10; use next_offset for additional devices.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string"},"device_id":{"type":"string","pattern":"^[a-f0-9]{64}$"},"offset":{"type":"integer","minimum":0,"maximum":10000},"limit":{"type":"integer","minimum":1,"maximum":10}},"required":["host_id"],"additionalProperties":false}`),
		},
		{
			Name:        "asset_smart_history",
			Description: "Read bounded stored SMART history for one device on an authorized asset. Requires host_id and device_id returned by asset_smart_read, and minutes (1..43200). Return exact numeric strings, received_at, actual sampled_at/expiry, stale, family and continuity, plus next_cursor. Never samples hardware or returns raw output. Gaps and source/configuration changes must not be treated as continuous counter growth or recovery. limit defaults to 5, maximum 10. For another page reuse returned end and the same minutes with next_cursor as cursor; optional end is RFC3339. Missing history is not evidence of healthy hardware.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string"},"device_id":{"type":"string","pattern":"^[a-f0-9]{64}$"},"minutes":{"type":"integer","minimum":1,"maximum":43200},"limit":{"type":"integer","minimum":1,"maximum":10},"cursor":{"type":"string","maxLength":1024},"end":{"type":"string","format":"date-time"}},"required":["host_id","device_id","minutes"],"additionalProperties":false}`),
		},
	}
}
