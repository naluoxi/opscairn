-- The SSH user CA and the SSH host key are independent. The CA seed is
-- encrypted by the Panel vault and is never part of a client response.
CREATE TABLE ssh_gateway_ca (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version uuid NOT NULL DEFAULT gen_random_uuid(),
    enabled boolean NOT NULL DEFAULT false,
    default_minutes integer NOT NULL DEFAULT 30,
    max_minutes integer NOT NULL DEFAULT 1440 CHECK (max_minutes BETWEEN 1 AND 1440),
    private_seed bytea,
    public_key bytea,
    CHECK (default_minutes BETWEEN 1 AND max_minutes),
    CHECK ((private_seed IS NULL) = (public_key IS NULL)),
    CHECK (NOT enabled OR public_key IS NOT NULL)
);
INSERT INTO ssh_gateway_ca (version) VALUES ('00000000-0000-0000-0000-000000000001');

-- id is also the OpenSSH serial. Keep the original route identity even if
-- inventory is later renamed, removed or replaced.
CREATE TABLE ssh_gateway_certificates (
    id bigint PRIMARY KEY CHECK (id > 0),
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    host_id bigint NOT NULL,
    host_name text NOT NULL,
    connection_number bigint NOT NULL,
    ssh_connection_id bigint,
    remote_user text NOT NULL,
    binding text NOT NULL CHECK (binding <> ''),
    login text NOT NULL,
    fingerprint text NOT NULL,
    certificate_hash bytea NOT NULL CHECK (octet_length(certificate_hash) = 32),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > issued_at),
    revoked_at timestamptz,
    UNIQUE (user_id, fingerprint)
);
CREATE INDEX ssh_gateway_certificates_owner ON ssh_gateway_certificates(user_id, issued_at DESC, id DESC);
CREATE INDEX ssh_gateway_certificates_grant ON ssh_gateway_certificates(grant_id, issued_at DESC, id DESC);
ALTER TABLE ssh_gateway_sessions ADD COLUMN certificate_id bigint REFERENCES ssh_gateway_certificates(id) ON DELETE CASCADE;
CREATE INDEX ssh_gateway_sessions_certificate ON ssh_gateway_sessions(certificate_id) WHERE certificate_id IS NOT NULL;

-- A certificate follows its issuing grant, not the short-lived OAuth access
-- token. Login and each live channel also require current terminal access.
CREATE VIEW ssh_gateway_certificate_status AS
SELECT c.*, g.client_name, CASE
    WHEN c.revoked_at IS NOT NULL OR NOT ca.enabled OR g.revoked_at IS NOT NULL THEN 'revoked'
    WHEN least(c.expires_at, g.expires_at) <= clock_timestamp() THEN 'expired'
    WHEN NOT m.enabled OR g.issued_at IS NULL OR NOT u.enabled OR u.removed_at IS NOT NULL
         OR u.security_version <> g.security_version
         OR NOT ('ssh.certificates' = ANY(string_to_array(g.scopes, ' ')))
         OR NOT (g.all_resources OR g.host_ids ? c.host_id::text)
         OR NOT EXISTS (SELECT 1 FROM ssh_access_targets t
             WHERE t.host_id = c.host_id AND t.connection_number = c.connection_number
               AND t.ssh_connection_id IS NOT DISTINCT FROM c.ssh_connection_id AND t.binding = c.binding)
        THEN 'revoked'
    ELSE 'active'
END AS status
FROM ssh_gateway_certificates c
JOIN users u ON u.id = c.user_id
JOIN mcp_grants g ON g.id = c.grant_id AND g.user_id = u.id
JOIN mcp_settings m ON m.singleton
JOIN ssh_gateway_ca ca ON ca.singleton;
