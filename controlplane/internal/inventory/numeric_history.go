package inventory

import (
	"fmt"
	"strings"
)

// The rollup prefix names the sum, count, min and max columns. Empty chart
// keys omit a metric from the corresponding projection.
type historyMetric struct {
	prefix, sampleColumn  string
	privateKey, publicKey string
}

var historyMetrics = []historyMetric{
	{"cpu", "cpu_usage", "cpu", "cpu"},
	{"memory", "memory_usage", "memory", "memory"},
	{"disk", "disk_usage", "disk", ""},
	{"disk_mount", "disk_mount", "", "disk"},
	{"swap", "swap", "swap", ""},
	{"load1", "load1", "load1", ""},
	{"load5", "load5", "load5", ""},
	{"load15", "load15", "load15", ""},
	{"connections", "connections", "connections", ""},
	{"tcp_connections", "tcp_connections", "tcp_connections", ""},
	{"udp_connections", "udp_connections", "udp_connections", ""},
	{"processes", "processes", "processes", ""},
	{"net_uplink_send", "net_uplink_send", "net_uplink_send", "net_uplink_send"},
	{"net_uplink_recv", "net_uplink_recv", "net_uplink_recv", "net_uplink_recv"},
	{"partial_send", "partial_send", "", "net_uplink_send"},
	{"partial_recv", "partial_recv", "", "net_uplink_recv"},
	{"net_send", "net_send", "net_send", ""},
	{"net_recv", "net_recv", "net_recv", ""},
}

// Only identifiers from historyMetrics enter the SQL built at startup.
// The same aggregation computes display buckets and stored rollups.
func aggregateMetrics(metrics []historyMetric, fromRollups bool) string {
	var columns []string
	for _, m := range metrics {
		sum, count := "sum(m."+m.sampleColumn+")::float8", "nullif(count(m."+m.sampleColumn+"),0)"
		minimum, maximum := "min(m."+m.sampleColumn+")", "max(m."+m.sampleColumn+")"
		if fromRollups {
			sum, count = "sum(m."+m.prefix+"_sum)", "sum(m."+m.prefix+"_count)"
			minimum, maximum = "min(m."+m.prefix+"_min)", "max(m."+m.prefix+"_max)"
		}
		columns = append(columns, sum+" AS "+m.prefix+"_sum", count+" AS "+m.prefix+"_count",
			minimum+" AS "+m.prefix+"_min", maximum+" AS "+m.prefix+"_max")
	}
	return strings.Join(columns, ",\n")
}

var networkByteColumns = []string{"net_sent_bytes", "net_received_bytes", "net_observation_count", "net_interval_start"}

func aggregateNetworkBytes(fromRollups, bounded bool) string {
	start := "m.net_interval_start"
	filter := ""
	if bounded {
		filter = start + " >= $2"
		if fromRollups {
			// Archived sums are indivisible and can include a recovered interval
			// that began before the archive bucket itself.
			filter += " AND m.bucket_at + m.resolution * interval '1 second' <= $3"
		}
		filter = " FILTER (WHERE " + filter + ")"
	}
	const coverage = "m.net_uplink_send IS NOT NULL AND m.net_uplink_recv IS NOT NULL AND m.sampled_at - m.net_interval_start <= interval '6 seconds'"
	count := "sum(m.net_observation_count)" + filter
	if !fromRollups {
		// Recovery bytes are measured, but their timing does not fill the gap.
		// A long interval or an absent rate affects only line continuity.
		var withinWindow string
		if bounded {
			withinWindow = " AND " + start + " >= $2"
		}
		count = "nullif(count(m.net_sent_bytes) FILTER (WHERE " + coverage + withinWindow + "),0)"
	}
	return "sum(m.net_sent_bytes)" + filter + " AS net_sent_bytes, sum(m.net_received_bytes)" + filter +
		" AS net_received_bytes, " + count + " AS net_observation_count, min(" + start + ")" + filter + " AS net_interval_start"
}

// Snapshot the pending rows before the SQL statement acquires its snapshot.
// If a flush commits between the two snapshots, prefer the stored row. This
// keeps the same bucket, missing-value and traffic rules for both sources.
func rawHistorySQL(parameter string) string {
	// Decode the pending slice once even when the dashboard's query plan
	// loops over the requested hosts.
	return `pending AS MATERIALIZED (
 SELECT p.* FROM jsonb_array_elements(` + parameter + `::jsonb) item
 CROSS JOIN LATERAL jsonb_populate_record(NULL::agent_metric_samples, item) p
 JOIN agents a ON a.id=p.agent_id AND a.host_id=(item->>'host_id')::bigint AND a.revoked_at IS NULL
 WHERE NOT EXISTS (SELECT 1 FROM agent_metric_samples m WHERE m.id=p.id)
), raw_samples AS (
 SELECT * FROM agent_metric_samples
 UNION ALL
 SELECT * FROM pending
)`
}

func buildHistorySQL(public bool) string {
	var metrics []historyMetric
	var series []string
	for _, m := range historyMetrics {
		key := m.privateKey
		if public {
			key = m.publicKey
		}
		if key == "" {
			continue
		}
		metrics = append(metrics, m)
		series = append(series, fmt.Sprintf("('%s', b.%s_sum, b.%s_count, b.%s_min, b.%s_max)",
			key, m.prefix, m.prefix, m.prefix, m.prefix))
	}

	// Aggregate in columns first. Expand only the resulting chart buckets
	// into series, so long-range reads do not expand each historical row.
	limit := ""
	if public {
		limit = " LIMIT 600"
	}
	const width = "($4::integer * interval '1 second')"
	return `WITH ` + rawHistorySQL("$6") + `, buckets AS (
 SELECT date_bin(` + width + `,m.sampled_at,'1970-01-01'::timestamptz) AS bucket,
 null::timestamptz AS first_archive,null::timestamptz AS last_archive,true AS raw,` + aggregateMetrics(metrics, false) + "," + aggregateNetworkBytes(false, true) + `
 FROM raw_samples m JOIN agents a ON a.id=m.agent_id
 WHERE a.host_id=$1 AND m.sampled_at >= $2 AND m.sampled_at < $3 AND ($5='' OR m.agent_id=$5)
 GROUP BY 1
 UNION ALL
 SELECT date_bin(` + width + `,m.bucket_at,'1970-01-01'::timestamptz) AS bucket,
 min(m.bucket_at),max(m.bucket_at + m.resolution * interval '1 second'),false,` + aggregateMetrics(metrics, true) + "," + aggregateNetworkBytes(true, true) + `
 FROM agent_metric_rollups m JOIN agents a ON a.id=m.agent_id
 WHERE a.host_id=$1 AND m.bucket_at >= $2 AND m.bucket_at < $3
   AND ($5='' OR (m.agent_id=$5 AND m.bucket_at + m.resolution * interval '1 second' <= $3))
 GROUP BY 1
), series AS (
 SELECT b.bucket,v.metric,sum(v.total) AS total,sum(v.n) AS n,min(v.low) AS low,max(v.high) AS high
 FROM buckets b CROSS JOIN LATERAL (VALUES ` + strings.Join(series, ",\n") + `) v(metric,total,n,low,high)
 WHERE v.n > 0 GROUP BY b.bucket,v.metric
), metrics AS (
 SELECT bucket,jsonb_object_agg(metric,jsonb_build_object('sum',total,'count',n,'min',low,'max',high)) AS values
 FROM series GROUP BY bucket
), traffic AS (
 SELECT bucket,
        greatest($2,CASE WHEN bool_or(raw) THEN bucket ELSE min(first_archive) END) AS bucket_start,
        least($3,CASE WHEN bool_or(raw) THEN greatest(bucket + ` + width + `,max(last_archive)) ELSE max(last_archive) END) AS bucket_end,
        sum(net_sent_bytes)::text AS sent,sum(net_received_bytes)::text AS received,min(net_interval_start) AS interval_start,
        coalesce(sum(net_observation_count)=sum(cpu_count),false) AS complete
 FROM buckets GROUP BY bucket
)
SELECT m.bucket,t.bucket_start,t.bucket_end,m.values,t.sent,t.received,t.interval_start,t.complete
FROM metrics m JOIN traffic t USING (bucket) ORDER BY m.bucket` + limit
}

// Delete exactly the rows being aggregated and merge their statistics into
// the destination. Both steps roll back together. This also handles late
// samples belonging to a bucket already archived by an earlier run.
func buildRollupSQL(fromRollups bool) string {
	source, at, resolution := "agent_metric_samples", "sampled_at", 60
	if fromRollups {
		source, at, resolution = "agent_metric_rollups", "bucket_at", 300
	}
	var columns, updates []string
	for _, m := range historyMetrics {
		for _, stat := range []string{"sum", "count", "min", "max"} {
			col := m.prefix + "_" + stat
			columns = append(columns, col)
			var merged string
			switch stat {
			case "sum", "count":
				merged = fmt.Sprintf("coalesce(dest.%[1]s + excluded.%[1]s, dest.%[1]s, excluded.%[1]s)", col)
			case "min":
				merged = "least(dest." + col + ", excluded." + col + ")"
			case "max":
				merged = "greatest(dest." + col + ", excluded." + col + ")"
			}
			updates = append(updates, col+" = "+merged)
		}
	}
	for _, col := range networkByteColumns {
		columns = append(columns, col)
		if col == "net_interval_start" {
			updates = append(updates, "net_interval_start = least(dest.net_interval_start, excluded.net_interval_start)")
		} else {
			updates = append(updates, fmt.Sprintf("%[1]s = coalesce(dest.%[1]s + excluded.%[1]s, dest.%[1]s, excluded.%[1]s)", col))
		}
	}
	filter := at + " < $1"
	if fromRollups {
		filter += " AND resolution = 60"
	}
	return fmt.Sprintf(`WITH moved AS (
 DELETE FROM %s WHERE %s RETURNING *
) INSERT INTO agent_metric_rollups AS dest (agent_id, bucket_at, resolution, %s)
SELECT m.agent_id, date_bin(%d * interval '1 second', m.%s, '1970-01-01'::timestamptz), %d, %s
FROM moved m WHERE m.%s >= $2 GROUP BY 1,2
ON CONFLICT (agent_id,bucket_at,resolution) DO UPDATE SET %s`,
		source, filter, strings.Join(columns, ", "), resolution, at, resolution,
		aggregateMetrics(historyMetrics, fromRollups)+", "+aggregateNetworkBytes(fromRollups, false), at, strings.Join(updates, ",\n"))
}

var (
	privateHistorySQL = buildHistorySQL(false)
	publicHistorySQL  = buildHistorySQL(true)
	archiveSamples    = buildRollupSQL(false)
	archiveMinutes    = buildRollupSQL(true)
)
