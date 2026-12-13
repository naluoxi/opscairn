package operation

import (
	"bytes"
	"encoding/json"
)

// Version zero is the original unversioned ledger. Its encrypted results
// contain unmasked output even when chat only received a masked preview.
type resultVersion uint8

const currentResultVersion resultVersion = 1

func (version resultVersion) text(value string) string {
	if version == currentResultVersion {
		return value
	}
	return redactExecutionText(value)
}

// Project the ledger before previewing it. Only protocol envelopes own
// recovery fields. Business JSON inside a result may use the same names.
func (version resultVersion) project(raw []byte, shell bool) json.RawMessage {
	const invalid = `{"error":"invalid_execution_result"}`
	// Only Shell and file receipts support replay. SQL rows are never replayed.
	if version != currentResultVersion {
		var legacy map[string]any
		decoder := json.NewDecoder(bytes.NewReader(raw))
		decoder.UseNumber()
		if !json.Valid(raw) || decoder.Decode(&legacy) != nil || legacy == nil {
			return json.RawMessage(invalid)
		}
		if _, changed := maskLegacyValue(legacy); changed {
			legacy["sensitive_output_redacted"] = true
		}
		raw, _ = json.Marshal(legacy)
	}
	var data map[string]json.RawMessage
	if json.Unmarshal(raw, &data) != nil || data == nil {
		return json.RawMessage(invalid)
	}
	stripRecoveryFields(data)
	public, err := json.Marshal(data)
	if err != nil {
		return json.RawMessage(invalid)
	}
	if shell && len(public) > 48*1024 {
		data["result"], _ = json.Marshal(map[string]any{"truncated": true, "preview": string(public[:16*1024])})
		public, _ = json.Marshal(data)
	}
	return public
}

func stripRecoveryFields(data map[string]json.RawMessage) {
	delete(data, "private_credential")
	delete(data, "file_snapshot")
	// Dispatch errors wrap the original envelope in result.
	if data["error"] != nil && data["result"] != nil {
		var nested map[string]json.RawMessage
		if json.Unmarshal(data["result"], &nested) == nil && nested != nil {
			stripRecoveryFields(nested)
			data["result"], _ = json.Marshal(nested)
		}
	}
}
