-- One shared policy. The encrypted Ed25519 seed is created on first save.
CREATE TABLE ssh_gateway_server (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version uuid NOT NULL DEFAULT gen_random_uuid(),
    enabled boolean NOT NULL DEFAULT false,
    listen_ip inet NOT NULL DEFAULT '127.0.0.1',
    listen_port integer NOT NULL DEFAULT 2222 CHECK (listen_port BETWEEN 1 AND 65535),
    public_host text NOT NULL DEFAULT '',
    public_port integer NOT NULL DEFAULT 2222 CHECK (public_port BETWEEN 1 AND 65535),
    public_key_auth boolean NOT NULL DEFAULT true,
    keyboard_interactive boolean NOT NULL DEFAULT false,
    require_key_totp boolean NOT NULL DEFAULT false,
    idle_minutes integer NOT NULL DEFAULT 30 CHECK (idle_minutes BETWEEN 1 AND 1440),
    max_connections_per_user integer NOT NULL DEFAULT 20 CHECK (max_connections_per_user BETWEEN 1 AND 100),
    host_key bytea,
    CHECK (public_key_auth OR keyboard_interactive),
    CHECK (public_key_auth OR NOT require_key_totp),
    CHECK (NOT enabled OR (public_host <> '' AND host_key IS NOT NULL))
);
INSERT INTO ssh_gateway_server (version) VALUES ('00000000-0000-0000-0000-000000000001');

-- A short lease lets other Panels enforce the same quota and disconnect a
-- session. A crashed instance cannot keep a slot indefinitely.
CREATE TABLE ssh_gateway_sessions (
    id uuid PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_ip inet NOT NULL,
    method text NOT NULL,
    fingerprint text NOT NULL,
    connected_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    lease_until timestamptz NOT NULL DEFAULT clock_timestamp() + interval '20 seconds',
    host_id bigint,
    connection_number bigint,
    binding text,
    CHECK ((host_id IS NULL) = (connection_number IS NULL)),
    FOREIGN KEY (host_id,connection_number) REFERENCES ssh_access_routes(host_id,connection_number) ON DELETE CASCADE
);
CREATE INDEX ssh_gateway_sessions_user ON ssh_gateway_sessions(user_id, lease_until);
CREATE INDEX ssh_gateway_sessions_expiry ON ssh_gateway_sessions(lease_until);
