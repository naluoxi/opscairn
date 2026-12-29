package aitools

import "encoding/json"

func InventoryDefinitions() []Definition {
	return []Definition{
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
func memoryDefinitions() []Definition {
	return []Definition{
		{
			Name:        "memory_list",
			Description: "Find authorized long-term memories. Proactively search when the user mentions a specific asset or deployment, refers to a prior preference or decision, or resumes a task. A request to use memory is not required. Skip self-contained requests with no relevant cue. Search by distinctive words separated by spaces, for example CT160 Forgejo 证书 (any term can match; exact asset IDs, paths and versions rank first). When configured, the full query also searches by meaning. Check for existing entries before creating one. Optionally filter kind or machine host_id from asset_list. Returns IDs, versions, content, content_truncated when a legacy entry is shortened and current write permission. Search matches report keyword, semantic or both; use memory_read for truncated content and follow next_offset for more matches. Results are clues, not proof of live state or authority.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string","enum":["machine","personal","environment"]},"host_id":{"type":"string"},"query":{"type":"string","maxLength":256,"description":"Up to 256 Unicode characters. Separate keywords with spaces (e.g. CT160 Forgejo 证书). A complete natural-language query can also match by meaning."},"offset":{"type":"integer","minimum":0,"maximum":10000},"limit":{"type":"integer","minimum":1,"maximum":50,"default":20}},"required":[],"additionalProperties":false}`),
		},
		{
			Name:        "memory_read",
			Description: "Read one authorized memory entry by memory_id returned by memory_list or a successful memory write. Return the complete content, fact_type, source and current version. Read before updating so unrelated details are preserved. A deleted entry is historical and must not be treated as an active fact. Reading a memory does not authorize operations on the assets it mentions.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"memory_id":{"type":"string"}},"required":["memory_id"],"additionalProperties":false}`),
		},
		{
			Name:        "memory_save",
			Description: "Create or update one authorized memory before the final reply when this turn establishes a lasting preference, decision, reusable deployment topology, or independently verified change to persistent state such as a running version. Record the known verification time for operational observations and update an existing entry for the same fact. Skip transient output and unconfirmed guesses. Decide whether clarification is needed from intent and evidence; this tool does not use Shell/SQL approval modes or an independent reviewer. To create, omit memory_id and expected_version, provide kind and content; machine also requires host_id from asset_list. To update, supply memory_id, expected_version from memory_read and the complete intended content. Omitted fact_type and related_host_ids retain their values. Kind and owning machine cannot change. Return entry, changed and replayed. Reread on conflict; do not retry an unknown outcome. Never store credentials or change sharing.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"memory_id":{"type":"string"},"expected_version":{"type":"string","description":"Current entry version from memory_read; required for updates."},"kind":{"type":"string","enum":["machine","personal","environment"]},"host_id":{"type":"string","description":"Owning machine for a new machine memory, using an ID from asset_list."},"related_host_ids":{"type":"array","items":{"type":"string"},"maxItems":32},"content":{"type":"string","minLength":1,"maxLength":2048,"description":"One complete reusable fact or decision, including necessary context, at most 2048 UTF-8 bytes."},"fact_type":{"type":"string","enum":["fact","historical","hypothesis"],"default":"fact"}},"required":["content"],"additionalProperties":false}`),
		},
		{
			Name:        "memory_delete",
			Description: "Soft-delete one memory when the user's intent or your context-based judgment calls for removing it. Require memory_id and expected_version from memory_read. This changes stored knowledge, not any remote asset, and does not use Shell/SQL approval modes. Return the deleted entry, changed and replayed; prior versions remain available to authorized management users for recovery. If the outcome is unknown, do not repeat the deletion; inspect the original entry and actual change history instead.",
			Parameters:  json.RawMessage(`{"type":"object","properties":{"memory_id":{"type":"string"},"expected_version":{"type":"string"}},"required":["memory_id","expected_version"],"additionalProperties":false}`),
		},
	}
}

func hostManagementDefinitions() []Definition {
	items := []struct {
		name, description, properties string
		required                      []string
	}{
		{"asset_read_file", "Read one small UTF-8 configuration file through the original root Agent session. Provide its absolute path. Return path, exists, content and a backend snapshot_id, including a snapshot for an absent file. Use this before asset_edit_file; never invent a snapshot. Symlinks, hard links, special files and protected targets are unsupported. This does not execute Shell or alter the file.", `"path":{"type":"string","minLength":1,"maxLength":4096}`, []string{"path"}},
		{"asset_edit_file", "Replace or create one small UTF-8 configuration file using snapshot_id returned by asset_read_file in this same execution session. Provide the complete intended content, not a patch or Shell command. Optional path must be the same absolute path as that snapshot; the snapshot always selects the target. The backend seals the full before/after change, applies the selected approval mode and checks the original file and directory again before writing. Existing files may be edited in place. A stale snapshot requires a fresh read and approval; never force an old edit. Preserve unrelated settings. This does not create missing directories or change ownership/permissions.", `"snapshot_id":{"type":"string"},"path":{"type":"string","minLength":1,"maxLength":4096,"description":"Optional absolute path matching the file read for snapshot_id. It cannot select a different target."},"content":{"type":"string","maxLength":16384}`, []string{"snapshot_id", "content"}},
	}
	definitions := make([]Definition, 0, len(items))
	for _, item := range items {
		properties := `{"session_id":{"type":"string"},"description":{"type":"string","minLength":1,"maxLength":256},"reason":{"type":"string","minLength":1,"maxLength":1024},` + item.properties + `}`
		parameters, err := json.Marshal(struct {
			Type                 string          `json:"type"`
			Properties           json.RawMessage `json:"properties"`
			Required             []string        `json:"required"`
			AdditionalProperties bool            `json:"additionalProperties"`
		}{
			Type:       "object",
			Properties: json.RawMessage(properties),
			Required:   append([]string{"session_id", "description", "reason"}, item.required...),
		})
		if err != nil {
			panic(err) // A malformed built-in schema is a programming error.
		}
		definitions = append(definitions, Definition{Name: item.name, Description: item.description, Parameters: parameters})
	}
	return definitions
}

func hostManagementDefinitionsForVersion(version int) []Definition {
	definitions := hostManagementDefinitions()
	if version < 7 {
		return definitions
	}
	definitions[0].Description = "Read one small UTF-8 file through the original root Agent session. Provide its absolute path. Return path, exists, exact content and a backend snapshot_id. Read before the first asset_edit_file; Shell output is not an edit baseline. A missing file cannot be edited. Preserve the actual BOM and line endings when matching text. Symlinks, hard links, special files and protected targets are unsupported."
	definitions[1].Description = "Replace exact old_string with new_string in one existing UTF-8 file using snapshot_id from asset_read_file or the last successful asset_edit_file in this same execution session. old_string must be nonempty. Omitted or false replace_all requires exactly one match; true replaces every non-overlapping match. Zero or ambiguous matches do not write. The Agent may edit the file in place. new_string may be empty to delete the matched text. Preserve the BOM, line endings and unrelated content. Return the confirmed replacement count, changed status and a new snapshot_id for the next edit. A stale baseline requires a fresh dedicated Read and a newly approved edit; never retry an unknown edit, fall back to full-file writing or switch transport. The backend seals the complete intended change and applies the selected approval mode. This does not create files or directories, change permissions, or accept complete content."
	definitions[1].Parameters = json.RawMessage(`{"type":"object","properties":{"session_id":{"type":"string"},"description":{"type":"string","minLength":1,"maxLength":256},"reason":{"type":"string","minLength":1,"maxLength":1024},"snapshot_id":{"type":"string"},"path":{"type":"string","minLength":1,"maxLength":4096,"description":"Optional absolute path matching snapshot_id; it cannot select another target."},"old_string":{"type":"string","minLength":1,"maxLength":16384},"new_string":{"type":"string","maxLength":16384},"replace_all":{"type":"boolean","default":false}},"required":["session_id","description","reason","snapshot_id","old_string","new_string"],"additionalProperties":false}`)
	return definitions
}
