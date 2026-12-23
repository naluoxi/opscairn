-- A transport can reconnect or multiplex work. A client must present an
-- opaque handle owned by the same grant to continue a particular task.
CREATE TABLE mcp_workspaces (
    id bigint PRIMARY KEY,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    work_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    touched_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_mcp_workspaces_grant ON mcp_workspaces(grant_id, touched_at);

-- Never store arguments, bearer tokens or raw tool results in this ledger.
CREATE TABLE mcp_tool_calls (
    id bigint PRIMARY KEY,
    work_id bigint NOT NULL REFERENCES mcp_workspaces(id) ON DELETE CASCADE,
    tool text NOT NULL,
    status text NOT NULL CHECK (status IN ('requested', 'succeeded', 'denied', 'failed', 'unknown')),
    resource_refs jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(resource_refs) = 'array'),
    started_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX idx_mcp_tool_calls_work ON mcp_tool_calls(work_id, id DESC);
