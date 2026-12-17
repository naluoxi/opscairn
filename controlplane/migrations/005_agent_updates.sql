ALTER TABLE hosts ADD COLUMN agent_auto_update boolean NOT NULL DEFAULT true;

CREATE TABLE agent_update_tasks (
    id uuid PRIMARY KEY,
    host_id bigint NOT NULL REFERENCES hosts(id),
    agent_id text NOT NULL REFERENCES agents(id),
    requested_by bigint,
    from_version text NOT NULL,
    to_version text NOT NULL,
    source_commit text NOT NULL,
    source_sha256 text NOT NULL,
    install_method text NOT NULL,
    commit_permitted boolean NOT NULL DEFAULT false,
    target_commit text NOT NULL,
    arch text NOT NULL,
    sha256 text NOT NULL,
    binary_sha256 text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    binary_size bigint NOT NULL CHECK (binary_size > 0),
    status text NOT NULL CHECK (status IN ('queued','waiting_idle','downloading','applying','committing','reconciling','succeeded','rolled_back','failed','cancelled')),
    reason text NOT NULL DEFAULT '',
    instance text NOT NULL DEFAULT '',
    attempt text NOT NULL DEFAULT '',
    retries integer NOT NULL DEFAULT 0,
    received bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    due_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    CHECK ((finished_at IS NOT NULL) = (status IN ('succeeded','rolled_back','failed','cancelled')))
);
CREATE UNIQUE INDEX agent_update_active ON agent_update_tasks(agent_id) WHERE finished_at IS NULL;
CREATE INDEX agent_update_history ON agent_update_tasks(agent_id, created_at DESC);
CREATE INDEX agent_update_target ON agent_update_tasks(sha256, finished_at DESC);
