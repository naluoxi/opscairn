// Package aitools exposes a bounded, read-only registry. Model arguments never
// provide an Actor, credential, SQL statement or network destination.
package aitools

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"

	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
)

const Version = 2
const MaxResultBytes = 48 * 1024

var ErrInvalid = errors.New("工具名称或参数无效")
var ErrResultTooLarge = errors.New("工具结果超过容量限制，请缩小查询范围")
var ErrContextRevoked = errors.New("目标资源当前不可访问")

type Definition struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	Parameters  json.RawMessage `json:"parameters"`
}

type Call struct {
	ID           string          `json:"call_id"`
	Name         string          `json:"name"`
	Arguments    json.RawMessage `json:"arguments"`
	SessionToken string          `json:"-"`
}

type Ref struct {
	Kind string   `json:"kind"`
	ID   idgen.ID `json:"id"`
}

type Outcome struct {
	Stop   bool
	Data   json.RawMessage
	Refs   []Ref
	Failed bool
}

func Decode(raw json.RawMessage, target any) error {
	if len(raw) == 0 || len(raw) > 16*1024 || !bytes.HasPrefix(bytes.TrimSpace(raw), []byte("{")) {
		return ErrInvalid
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(target) != nil {
		return ErrInvalid
	}
	var trailing any
	if !errors.Is(decoder.Decode(&trailing), io.EOF) {
		return ErrInvalid
	}
	return nil
}

func Definitions() []Definition {
	// Stable order/schema text across requests helps native prefix caching.
	return []Definition{
		{"list_assets", "List the names, IDs, and Agent online status of assets the current user is authorized to view. Return only authorized assets.", json.RawMessage(`{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":10000}},"required":[],"additionalProperties":false}`)},
		{"get_asset_metrics", "Read the latest CPU, memory and disk percentages, available TCP and UDP socket counts, and sampling time for one authorized asset. Do not substitute zero for missing samples.", json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string","description":"An asset ID returned by list_assets"}},"required":["host_id"],"additionalProperties":false}`)},
		{"get_asset_metric_history", "Read monitoring averages and extrema for an authorized asset over the specified number of past minutes. Legacy connections may include other socket types. Keep them separate from tcp_connections and udp_connections. Do not execute remote commands.", json.RawMessage(`{"type":"object","properties":{"host_id":{"type":"string"},"minutes":{"type":"integer","minimum":1,"maximum":43200}},"required":["host_id","minutes"],"additionalProperties":false}`)},
		{"list_databases", "List connection IDs, names, engines, and database names for which the current user has independent database view permission. Do not return accounts, addresses, or credentials.", json.RawMessage(`{"type":"object","properties":{"offset":{"type":"integer","minimum":0,"maximum":10000}},"required":[],"additionalProperties":false}`)},
		{"get_database_schema", "Read schema, table, or column names and types from an authorized database. Internally execute only fixed read-only metadata SQL. Do not accept user SQL or read table data, default expressions, or index definitions.", json.RawMessage(`{"type":"object","properties":{"database_id":{"type":"string"},"kind":{"type":"string","enum":["schemas","tables","columns"]},"schema":{"type":"string"},"table":{"type":"string"}},"required":["database_id","kind"],"additionalProperties":false}`)},
	}
}
