ALTER TABLE agent_metric_latest
    ADD COLUMN network_reported_at bigint,
    ADD COLUMN network_counter_baseline jsonb;

ALTER TABLE agent_metric_samples
    ADD COLUMN net_sent_bytes numeric(20,0),
    ADD COLUMN net_received_bytes numeric(20,0),
    ADD COLUMN net_interval_start timestamptz;

ALTER TABLE agent_metric_rollups
    ADD COLUMN net_sent_bytes numeric,
    ADD COLUMN net_received_bytes numeric,
    ADD COLUMN net_observation_count bigint,
    ADD COLUMN net_interval_start timestamptz;
