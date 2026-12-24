CREATE TABLE ssh_gateway_keys (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    algorithm text NOT NULL,
    fingerprint text NOT NULL,
    public_key bytea NOT NULL CHECK (octet_length(public_key) BETWEEN 1 AND 8192),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    UNIQUE (user_id, name),
    UNIQUE (user_id, fingerprint)
);
