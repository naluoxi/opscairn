-- Protected terms are shared across a grant, including separate work IDs.
-- A null envelope signals that the safe bound was exceeded. Never truncate
-- disclosure history and silently allow a partial comparison.
CREATE TABLE mcp_web_contexts (
    grant_id bigint PRIMARY KEY REFERENCES mcp_grants(id) ON DELETE CASCADE,
    encrypted_terms bytea,
    CHECK (encrypted_terms IS NULL OR octet_length(encrypted_terms) BETWEEN 1 AND 4194368)
);
