-- The migration runner commits this file and its ledger entry together.
-- Keep the source fixed from projection through verification and removal.
LOCK TABLE agent_metrics, metric_rollups IN ACCESS EXCLUSIVE MODE;

-- The full HostDetails snapshot remains in agent_metric_latest.
CREATE TABLE agent_metric_samples (
    id bigint PRIMARY KEY,
    agent_id text NOT NULL REFERENCES agents(id),
    sampled_at timestamptz NOT NULL,
    cpu_usage double precision NOT NULL,
    memory_usage double precision NOT NULL,
    disk_usage double precision NOT NULL,
    disk_mount double precision,
    swap double precision,
    load1 double precision,
    load5 double precision,
    load15 double precision,
    connections bigint,
    processes bigint,
    net_uplink_send double precision,
    net_uplink_recv double precision,
    partial_send double precision,
    partial_recv double precision,
    net_send double precision,
    net_recv double precision
);
CREATE INDEX idx_agent_metric_samples_agent_time ON agent_metric_samples (agent_id, sampled_at DESC);
CREATE INDEX idx_agent_metric_samples_time ON agent_metric_samples (sampled_at);

-- A metric can be absent even in an existing archive bucket. Preserve NULLs,
-- including for old buckets without a mount percentage or memory statistic.
CREATE TABLE agent_metric_rollups (
    agent_id text NOT NULL REFERENCES agents(id),
    bucket_at timestamptz NOT NULL,
    resolution integer NOT NULL CHECK (resolution IN (60, 300)),
    cpu_sum double precision,
    cpu_min double precision,
    cpu_max double precision,
    memory_sum double precision,
    memory_min double precision,
    memory_max double precision,
    disk_sum double precision,
    disk_min double precision,
    disk_max double precision,
    disk_mount_sum double precision,
    disk_mount_min double precision,
    disk_mount_max double precision,
    swap_sum double precision,
    swap_min double precision,
    swap_max double precision,
    load1_sum double precision,
    load1_min double precision,
    load1_max double precision,
    load5_sum double precision,
    load5_min double precision,
    load5_max double precision,
    load15_sum double precision,
    load15_min double precision,
    load15_max double precision,
    connections_sum double precision,
    connections_min double precision,
    connections_max double precision,
    processes_sum double precision,
    processes_min double precision,
    processes_max double precision,
    net_uplink_send_sum double precision,
    net_uplink_send_min double precision,
    net_uplink_send_max double precision,
    net_uplink_recv_sum double precision,
    net_uplink_recv_min double precision,
    net_uplink_recv_max double precision,
    partial_send_sum double precision,
    partial_send_min double precision,
    partial_send_max double precision,
    partial_recv_sum double precision,
    partial_recv_min double precision,
    partial_recv_max double precision,
    net_send_sum double precision,
    net_send_min double precision,
    net_send_max double precision,
    net_recv_sum double precision,
    net_recv_min double precision,
    net_recv_max double precision,
    cpu_count integer,
    memory_count integer,
    disk_count integer,
    disk_mount_count integer,
    swap_count integer,
    load1_count integer,
    load5_count integer,
    load15_count integer,
    connections_count integer,
    processes_count integer,
    net_uplink_send_count integer,
    net_uplink_recv_count integer,
    partial_send_count integer,
    partial_recv_count integer,
    net_send_count integer,
    net_recv_count integer,
    PRIMARY KEY (agent_id, bucket_at, resolution)
);
CREATE INDEX idx_agent_metric_rollups_time ON agent_metric_rollups (bucket_at);

-- Older Panels exposed each recorded summary key as a chart series. An
-- unrecognized series must survive a failed upgrade instead of being lost.
DO $$
DECLARE
    unknown_key text;
BEGIN
    SELECT k INTO unknown_key FROM agent_metrics
    CROSS JOIN LATERAL jsonb_object_keys(summary - ARRAY[
        'swap', 'load1', 'load5', 'load15', 'connections', 'processes',
        'net_uplink_send', 'net_uplink_recv', 'net_send', 'net_recv'
    ]) AS keys(k) LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'Unmapped monitoring series in agent_metrics.summary: %', unknown_key;
    END IF;

    SELECT k INTO unknown_key FROM metric_rollups
    CROSS JOIN LATERAL jsonb_object_keys(stats - ARRAY[
        'cpu', 'memory', 'disk', 'disk_mount', 'swap', 'load1', 'load5', 'load15',
        'connections', 'processes', 'net_uplink_send', 'net_uplink_recv', 'partial_send', 'partial_recv', 'net_send', 'net_recv'
    ]) AS keys(k) LIMIT 1;
    IF FOUND THEN
        RAISE EXCEPTION 'Unmapped monitoring series in metric_rollups.stats: %', unknown_key;
    END IF;
END $$;

-- These transaction-local projections are also the reference for checking
-- every converted row. They are dropped before the migration commits.
CREATE VIEW migration_001_samples AS
SELECT
    id, agent_id, sampled_at, cpu_usage, memory_usage, disk_usage,
    monitor_mount_percent(details) AS disk_mount,
    (summary->>'swap')::double precision AS swap,
    (summary->>'load1')::double precision AS load1,
    (summary->>'load5')::double precision AS load5,
    (summary->>'load15')::double precision AS load15,
    (summary->>'connections')::numeric AS connections,
    (summary->>'processes')::numeric AS processes,
    (summary->>'net_uplink_send')::double precision AS net_uplink_send,
    (summary->>'net_uplink_recv')::double precision AS net_uplink_recv,
    CASE WHEN NOT (summary ? 'net_uplink_send')
              AND jsonb_typeof(details->'network_uplinks'->'send_rate') = 'number'
         THEN (details->'network_uplinks'->>'send_rate')::double precision END AS partial_send,
    CASE WHEN NOT (summary ? 'net_uplink_recv')
              AND jsonb_typeof(details->'network_uplinks'->'recv_rate') = 'number'
         THEN (details->'network_uplinks'->>'recv_rate')::double precision END AS partial_recv,
    (summary->>'net_send')::double precision AS net_send,
    (summary->>'net_recv')::double precision AS net_recv
FROM agent_metrics;

-- Copy existing statistics at their recorded resolution, including series
-- from older Agents. Each metric keeps its own count and definition.
CREATE VIEW migration_001_rollups AS
SELECT
    agent_id, bucket_at, resolution,
    (stats->'cpu'->>'sum')::double precision AS cpu_sum,
    (stats->'cpu'->>'min')::double precision AS cpu_min,
    (stats->'cpu'->>'max')::double precision AS cpu_max,
    (stats->'memory'->>'sum')::double precision AS memory_sum,
    (stats->'memory'->>'min')::double precision AS memory_min,
    (stats->'memory'->>'max')::double precision AS memory_max,
    (stats->'disk'->>'sum')::double precision AS disk_sum,
    (stats->'disk'->>'min')::double precision AS disk_min,
    (stats->'disk'->>'max')::double precision AS disk_max,
    (stats->'disk_mount'->>'sum')::double precision AS disk_mount_sum,
    (stats->'disk_mount'->>'min')::double precision AS disk_mount_min,
    (stats->'disk_mount'->>'max')::double precision AS disk_mount_max,
    (stats->'swap'->>'sum')::double precision AS swap_sum,
    (stats->'swap'->>'min')::double precision AS swap_min,
    (stats->'swap'->>'max')::double precision AS swap_max,
    (stats->'load1'->>'sum')::double precision AS load1_sum,
    (stats->'load1'->>'min')::double precision AS load1_min,
    (stats->'load1'->>'max')::double precision AS load1_max,
    (stats->'load5'->>'sum')::double precision AS load5_sum,
    (stats->'load5'->>'min')::double precision AS load5_min,
    (stats->'load5'->>'max')::double precision AS load5_max,
    (stats->'load15'->>'sum')::double precision AS load15_sum,
    (stats->'load15'->>'min')::double precision AS load15_min,
    (stats->'load15'->>'max')::double precision AS load15_max,
    (stats->'connections'->>'sum')::double precision AS connections_sum,
    (stats->'connections'->>'min')::double precision AS connections_min,
    (stats->'connections'->>'max')::double precision AS connections_max,
    (stats->'processes'->>'sum')::double precision AS processes_sum,
    (stats->'processes'->>'min')::double precision AS processes_min,
    (stats->'processes'->>'max')::double precision AS processes_max,
    (stats->'net_uplink_send'->>'sum')::double precision AS net_uplink_send_sum,
    (stats->'net_uplink_send'->>'min')::double precision AS net_uplink_send_min,
    (stats->'net_uplink_send'->>'max')::double precision AS net_uplink_send_max,
    (stats->'net_uplink_recv'->>'sum')::double precision AS net_uplink_recv_sum,
    (stats->'net_uplink_recv'->>'min')::double precision AS net_uplink_recv_min,
    (stats->'net_uplink_recv'->>'max')::double precision AS net_uplink_recv_max,
    (stats->'partial_send'->>'sum')::double precision AS partial_send_sum,
    (stats->'partial_send'->>'min')::double precision AS partial_send_min,
    (stats->'partial_send'->>'max')::double precision AS partial_send_max,
    (stats->'partial_recv'->>'sum')::double precision AS partial_recv_sum,
    (stats->'partial_recv'->>'min')::double precision AS partial_recv_min,
    (stats->'partial_recv'->>'max')::double precision AS partial_recv_max,
    (stats->'net_send'->>'sum')::double precision AS net_send_sum,
    (stats->'net_send'->>'min')::double precision AS net_send_min,
    (stats->'net_send'->>'max')::double precision AS net_send_max,
    (stats->'net_recv'->>'sum')::double precision AS net_recv_sum,
    (stats->'net_recv'->>'min')::double precision AS net_recv_min,
    (stats->'net_recv'->>'max')::double precision AS net_recv_max,
    (stats->'cpu'->>'count')::numeric AS cpu_count,
    (stats->'memory'->>'count')::numeric AS memory_count,
    (stats->'disk'->>'count')::numeric AS disk_count,
    (stats->'disk_mount'->>'count')::numeric AS disk_mount_count,
    (stats->'swap'->>'count')::numeric AS swap_count,
    (stats->'load1'->>'count')::numeric AS load1_count,
    (stats->'load5'->>'count')::numeric AS load5_count,
    (stats->'load15'->>'count')::numeric AS load15_count,
    (stats->'connections'->>'count')::numeric AS connections_count,
    (stats->'processes'->>'count')::numeric AS processes_count,
    (stats->'net_uplink_send'->>'count')::numeric AS net_uplink_send_count,
    (stats->'net_uplink_recv'->>'count')::numeric AS net_uplink_recv_count,
    (stats->'partial_send'->>'count')::numeric AS partial_send_count,
    (stats->'partial_recv'->>'count')::numeric AS partial_recv_count,
    (stats->'net_send'->>'count')::numeric AS net_send_count,
    (stats->'net_recv'->>'count')::numeric AS net_recv_count
FROM metric_rollups;

INSERT INTO agent_metric_samples SELECT * FROM migration_001_samples;
INSERT INTO agent_metric_rollups SELECT * FROM migration_001_rollups;

-- Compare the primary keys and every projected value. A full join catches
-- missing and extra rows. IS DISTINCT FROM distinguishes a missing reading
-- from a real zero and detects any rounding of integer counters on assignment.
DO $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM migration_001_samples src
        FULL JOIN agent_metric_samples dst USING (id)
        WHERE src.id IS NULL OR dst.id IS NULL
           OR ROW(src.*) IS DISTINCT FROM ROW(dst.*)
    ) THEN
        RAISE EXCEPTION 'Monitoring sample verification failed';
    END IF;
    IF EXISTS (
        SELECT 1 FROM migration_001_rollups src
        FULL JOIN agent_metric_rollups dst USING (agent_id, bucket_at, resolution)
        WHERE src.agent_id IS NULL OR dst.agent_id IS NULL
           OR ROW(src.*) IS DISTINCT FROM ROW(dst.*)
    ) THEN
        RAISE EXCEPTION 'Monitoring rollup verification failed';
    END IF;
END $$;

DROP VIEW migration_001_samples, migration_001_rollups;
DROP TABLE agent_metrics, metric_rollups;
