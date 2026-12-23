-- MCP access is opt-in. A grant authenticates an OAuth client, never a
-- browser session. Password changes and account disablement invalidate it.
CREATE TABLE mcp_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    enabled boolean NOT NULL DEFAULT false,
    origin text NOT NULL DEFAULT '',
    CHECK (NOT enabled OR origin <> '')
);
INSERT INTO mcp_settings DEFAULT VALUES;

CREATE TABLE mcp_oauth_clients (
    client_id text PRIMARY KEY,
    client_name text NOT NULL,
    redirect_uris jsonb NOT NULL CHECK (jsonb_typeof(redirect_uris) = 'array'),
    expires_at timestamptz NOT NULL
);
CREATE INDEX idx_mcp_oauth_clients_expiry ON mcp_oauth_clients(expires_at);

-- Short-lived request handles are bound to the login that viewed consent.
CREATE TABLE mcp_oauth_requests (
    request_hash text PRIMARY KEY,
    session_hash text,
    client_id text NOT NULL,
    client_name text NOT NULL,
    redirect_uri text NOT NULL,
    challenge text NOT NULL,
    state text NOT NULL,
    scopes text NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX idx_mcp_oauth_requests_expiry ON mcp_oauth_requests(expires_at);

CREATE TABLE mcp_grants (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    security_version bigint NOT NULL,
    client_id text NOT NULL,
    client_name text NOT NULL,
    scopes text NOT NULL CHECK (scopes <> ''),
    all_resources boolean NOT NULL,
    host_ids jsonb NOT NULL CHECK (jsonb_typeof(host_ids) = 'array'),
    database_ids jsonb NOT NULL CHECK (jsonb_typeof(database_ids) = 'array'),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    issued_at timestamptz,
    last_used_at timestamptz,
    revoked_at timestamptz,
    CHECK (NOT all_resources OR (host_ids = '[]' AND database_ids = '[]'))
);
CREATE INDEX idx_mcp_grants_owner ON mcp_grants(user_id, created_at DESC) WHERE revoked_at IS NULL;

-- Retain only hashes. Spent refresh tokens identify their grant on reuse.
CREATE TABLE mcp_oauth_tokens (
    token_hash text PRIMARY KEY,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('code','access','refresh')),
    redirect_uri text,
    challenge text,
    expires_at timestamptz NOT NULL,
    spent_at timestamptz,
    CHECK ((kind = 'code') = (redirect_uri IS NOT NULL AND challenge IS NOT NULL))
);
CREATE UNIQUE INDEX idx_mcp_oauth_current ON mcp_oauth_tokens(grant_id, kind) WHERE spent_at IS NULL;
CREATE INDEX idx_mcp_oauth_tokens_expiry ON mcp_oauth_tokens(expires_at);
CREATE INDEX idx_mcp_oauth_tokens_grant ON mcp_oauth_tokens(grant_id);
