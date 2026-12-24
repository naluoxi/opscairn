package aitools

import (
	"context"
	"encoding/json"
	"fmt"
	"strconv"
	"time"

	"github.com/naluoxi/opscairn/controlplane/internal/auth"
	"github.com/naluoxi/opscairn/controlplane/internal/authz"
	"github.com/naluoxi/opscairn/controlplane/internal/dbworkspace"
	"github.com/naluoxi/opscairn/controlplane/internal/idgen"
	"github.com/naluoxi/opscairn/controlplane/internal/inventory"
	"github.com/naluoxi/opscairn/controlplane/internal/monitoralerts"
	"github.com/naluoxi/opscairn/controlplane/internal/operation"
)

// ResourceScope narrows a user's existing permissions. Implementations must
// never broaden them. Registry checks the user's ACL independently.
type ResourceScope interface {
	AllowsHost(idgen.ID) bool
	AllowsDatabase(idgen.ID) bool
}

type Registry struct {
	scope      ResourceScope
	scoped     bool
	checkGrant func(context.Context) error
	inventory  *inventory.Store
	access     *authz.Service
	databases  *dbworkspace.Service
	operations *operation.Service
	threshold  time.Duration
	alerts     *monitoralerts.Service
}

// Scoped returns a per-call view. Never change the shared registry's scope.
func (r *Registry) Scoped(scope ResourceScope, check func(context.Context) error) *Registry {
	c := *r
	c.scope, c.checkGrant, c.scoped = scope, check, true
	return &c
}

func (r *Registry) WithAlerts(alerts *monitoralerts.Service) *Registry {
	r.alerts = alerts
	return r
}

func New(inv *inventory.Store, access *authz.Service, databases *dbworkspace.Service, operations *operation.Service, threshold time.Duration) *Registry {
	return &Registry{inventory: inv, access: access, databases: databases, operations: operations, threshold: threshold}
}

func (r *Registry) Check(ctx context.Context, actor *auth.User, refs []Ref) error {
	if r.scoped {
		if r.scope == nil || r.checkGrant == nil || r.checkGrant(ctx) != nil {
			return ErrContextRevoked
		}
	}
	for _, ref := range refs {
		if r.scope != nil {
			switch ref.Kind {
			case "host", "docker_host":
				if !r.scope.AllowsHost(ref.ID) {
					return ErrContextRevoked
				}
			case "database":
				if !r.scope.AllowsDatabase(ref.ID) {
					return ErrContextRevoked
				}
			}
		}
		var allowed bool
		var err error
		switch ref.Kind {
		case "host":
			allowed, err = r.access.CanAccessHost(ctx, actor, ref.ID)
		case "docker_host":
			allowed, err = r.access.CanPerformHost(ctx, actor, ref.ID, authz.DockerView)
		case "database":
			allowed, err = r.access.CanAccessDatabase(ctx, actor, ref.ID, false)
		default:
			return ErrContextRevoked
		}
		if err != nil {
			return err
		}
		if !allowed {
			return ErrContextRevoked
		}
	}
	return nil
}

func resourceID(value string) (idgen.ID, error) {
	id, err := strconv.ParseInt(value, 10, 64)
	if err != nil || id <= 0 {
		return 0, ErrInvalid
	}
	return idgen.ID(id), nil
}

func (r *Registry) Execute(ctx context.Context, actor *auth.User, call Call) (Outcome, error) {
	if r.scoped && (r.scope == nil || r.checkGrant == nil) {
		return Outcome{}, ErrContextRevoked
	}
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	data, refs, err := r.execute(ctx, actor, call)
	if err != nil {
		return Outcome{}, err
	}
	if err := r.Check(ctx, actor, refs); err != nil {
		return Outcome{}, err
	}
	encoded, err := json.Marshal(data)
	if err != nil {
		return Outcome{}, err
	}
	if len(encoded) > MaxResultBytes {
		return Outcome{}, ErrResultTooLarge
	}
	return Outcome{Data: encoded, Refs: refs}, nil
}

func (r *Registry) execute(ctx context.Context, actor *auth.User, call Call) (any, []Ref, error) {
	switch call.Name {
	case "alert_get_context":
		return r.alertContext(ctx, actor, call)
	case "list_assets", "list_assets_inventory", "list_databases":
		var args struct {
			Offset int `json:"offset"`
		}
		if Decode(call.Arguments, &args) != nil || args.Offset < 0 || args.Offset > 10000 {
			return nil, nil, ErrInvalid
		}
		refs := []Ref{}
		items := []any{}
		if call.Name == "list_assets" || call.Name == "list_assets_inventory" {
			hosts, err := r.inventory.ListHosts(ctx, r.threshold)
			if err != nil {
				return nil, nil, err
			}
			visible := 0
			for _, host := range hosts {
				if r.scope != nil && !r.scope.AllowsHost(host.HostID) {
					continue
				}
				allowed, err := r.access.CanAccessHost(ctx, actor, host.HostID)
				if err != nil {
					return nil, nil, err
				}
				if !allowed {
					continue
				}
				visible++
				if visible <= args.Offset {
					continue
				}
				if len(items) == 25 {
					return map[string]any{"items": items, "next_offset": args.Offset + 25}, refs, nil
				}
				item := map[string]any{"id": host.HostID, "name": host.Name, "agent_online": host.Online}
				if r.scoped {
					item["host_number"] = fmt.Sprintf("%03d", host.AccessNumber)
				}
				if call.Name == "list_assets_inventory" {
					name := []rune(host.Name)
					item["name"] = string(name[:min(64, len(name))])
					item["name_truncated"] = len(name) > 64
				}
				if call.Name == "list_assets_inventory" && r.operations != nil {
					docker, err := r.operations.DockerOverview(ctx, actor, host)
					if err != nil {
						return nil, nil, err
					}
					if docker != nil {
						item["docker"] = docker
						refs = append(refs, Ref{"docker_host", host.HostID})
					}
					item["smart"] = map[string]any{"collection_enabled": host.SmartEnabled, "source": "cached_only"}
				}
				items = append(items, item)
				refs = append(refs, Ref{"host", host.HostID})
			}
		} else {
			connections, err := r.databases.List(ctx, actor)
			if err != nil {
				return nil, nil, err
			}
			visible := 0
			for _, connection := range connections {
				if r.scope != nil && !r.scope.AllowsDatabase(connection.ID) {
					continue
				}
				visible++
				if visible <= args.Offset {
					continue
				}
				if len(items) == 25 {
					return map[string]any{"items": items, "next_offset": args.Offset + 25}, refs, nil
				}
				items = append(items, map[string]any{"id": connection.ID, "name": connection.Name, "engine": connection.Engine, "database": connection.Database})
				refs = append(refs, Ref{"database", connection.ID})
			}
		}
		return map[string]any{"items": items, "next_offset": nil}, refs, nil
	case "asset_docker_read", "asset_smart_read", "asset_smart_history":
		return r.readInventory(ctx, actor, call)
	case "get_asset_metrics", "get_asset_metric_history":
		var args struct {
			HostID  string `json:"host_id"`
			Minutes int    `json:"minutes"`
		}
		if Decode(call.Arguments, &args) != nil {
			return nil, nil, ErrInvalid
		}
		id, err := resourceID(args.HostID)
		if err != nil {
			return nil, nil, err
		}
		refs := []Ref{{"host", id}}
		if err := r.Check(ctx, actor, refs); err != nil {
			return nil, nil, err
		}
		if call.Name == "get_asset_metric_history" {
			if args.Minutes < 1 || args.Minutes > 43200 {
				return nil, nil, ErrInvalid
			}
			end := time.Now().UTC()
			start := end.Add(-time.Duration(args.Minutes) * time.Minute)
			points, err := r.inventory.History(ctx, id, start, end)
			if err != nil {
				return nil, nil, err
			}
			return summarizeHistory(id, start, end, points), refs, nil
		}
		if args.Minutes != 0 {
			return nil, nil, ErrInvalid
		}
		hosts, err := r.inventory.ListHosts(ctx, r.threshold)
		if err != nil {
			return nil, nil, err
		}
		for _, host := range hosts {
			if host.HostID == id {
				data := map[string]any{"host_id": id, "name": host.Name, "agent_online": host.Online, "metrics": nil}
				if metric := host.LatestMetric; metric != nil {
					data["metrics"] = latestMetrics(metric)
				}
				return data, refs, nil
			}
		}
		return nil, nil, authz.ErrNotFound
	case "get_database_schema":
		var args struct {
			DatabaseID string `json:"database_id"`
			Kind       string `json:"kind"`
			Schema     string `json:"schema"`
			Table      string `json:"table"`
		}
		if Decode(call.Arguments, &args) != nil {
			return nil, nil, ErrInvalid
		}
		id, err := resourceID(args.DatabaseID)
		if err != nil {
			return nil, nil, err
		}
		if args.Kind != "schemas" && args.Kind != "tables" && args.Kind != "columns" {
			return nil, nil, ErrInvalid
		}
		if args.Kind == "columns" && (args.Schema == "" || args.Table == "") {
			return nil, nil, ErrInvalid
		}
		var result dbworkspace.Result
		if r.scoped {
			check := func(ctx context.Context) error {
				return r.Check(ctx, actor, []Ref{{"database", id}})
			}
			result, err = r.operations.DatabaseMetadataDirect(ctx, actor, check, id, args.Kind, args.Schema, args.Table)
		} else {
			result, err = r.operations.DatabaseMetadataForSession(ctx, actor, call.SessionToken, id, args.Kind, args.Schema, args.Table)
		}
		if err != nil {
			return nil, nil, err
		}
		// Never expose column defaults or index definitions, which can contain
		// embedded credentials or application literals.
		width := len(result.Columns)
		if args.Kind == "columns" {
			width = min(3, width)
		}
		rows := make([][]*string, 0, min(100, len(result.Rows)))
		for _, row := range result.Rows {
			if len(rows) == 100 {
				break
			}
			rows = append(rows, row[:min(width, len(row))])
		}
		return map[string]any{"columns": result.Columns[:width], "rows": rows, "truncated": result.Truncated || len(result.Rows) > 100, "execution": "fixed_read_only_metadata_sql", "table_data_read": false}, []Ref{{"database", id}}, nil
	}
	return nil, nil, ErrInvalid
}

type historyValue struct {
	Mean    float64 `json:"mean"`
	Minimum float64 `json:"minimum"`
	Maximum float64 `json:"maximum"`
	Samples int     `json:"samples"`
	sum     float64
}

func summarizeHistory(host idgen.ID, start, end time.Time, points []inventory.HistoryPoint) any {
	values := map[string]*historyValue{}
	for _, point := range points {
		for name, value := range point.Values {
			count := point.Samples[name]
			if count <= 0 {
				continue
			}
			aggregate := values[name]
			if aggregate == nil {
				aggregate = &historyValue{Minimum: point.Minimum[name], Maximum: point.Maximum[name]}
				values[name] = aggregate
			}
			aggregate.sum += value * float64(count)
			aggregate.Samples += count
			aggregate.Minimum = min(aggregate.Minimum, point.Minimum[name])
			aggregate.Maximum = max(aggregate.Maximum, point.Maximum[name])
		}
	}
	for _, value := range values {
		value.Mean = value.sum / float64(value.Samples)
	}
	return map[string]any{"host_id": host, "start": start, "end": end, "buckets": len(points), "values": values, "note": "仅统计实际采样，缺失不补零，网络速率单位为B/s"}
}

// Only numeric operational facts are selected; interface addresses, host
// descriptions, mount paths and other arbitrary inventory text stay out.
func latestMetrics(metric *inventory.MetricView) map[string]any {
	out := map[string]any{"cpu_percent": metric.CPUUsage, "memory_percent": metric.MemoryUsage, "disk_percent": metric.DiskUsage, "uptime_seconds": metric.UptimeSecs, "sampled_at": metric.SampledAt}
	var details map[string]json.RawMessage
	if json.Unmarshal(metric.Details, &details) != nil {
		return out
	}
	for _, key := range []string{"memory", "swap", "load", "connection_count", "tcp_connection_count", "udp_connection_count", "process_count"} {
		if value, ok := details[key]; ok {
			out[key] = value
		}
	}
	var networks []struct {
		Loopback bool     `json:"loopback"`
		Send     *float64 `json:"send_rate"`
		Receive  *float64 `json:"recv_rate"`
	}
	if json.Unmarshal(details["networks"], &networks) == nil {
		send, receive := 0.0, 0.0
		available := false
		for _, network := range networks {
			if !network.Loopback && network.Send != nil && network.Receive != nil {
				available = true
				send += *network.Send
				receive += *network.Receive
			}
		}
		if available {
			out["network_send_bps"], out["network_receive_bps"] = send, receive
		}
	}
	return out
}
