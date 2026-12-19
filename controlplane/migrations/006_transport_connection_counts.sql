-- Legacy connections included other socket families. Leave the new columns
-- NULL on old rows and count valid observations independently per protocol.
ALTER TABLE agent_metric_samples
    ADD COLUMN tcp_connections bigint,
    ADD COLUMN udp_connections bigint;

ALTER TABLE agent_metric_rollups
    ADD COLUMN tcp_connections_sum double precision,
    ADD COLUMN tcp_connections_count integer,
    ADD COLUMN tcp_connections_min double precision,
    ADD COLUMN tcp_connections_max double precision,
    ADD COLUMN udp_connections_sum double precision,
    ADD COLUMN udp_connections_count integer,
    ADD COLUMN udp_connections_min double precision,
    ADD COLUMN udp_connections_max double precision;
