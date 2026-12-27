-- Keep grant IDs for audit and memory provenance. A web-only grant has no
-- remaining permission. Retain its original scope on the revoked record.
UPDATE mcp_grants SET revoked_at = now()
WHERE scopes = 'web' AND revoked_at IS NULL;

UPDATE mcp_grants
SET scopes = array_to_string(array_remove(string_to_array(scopes, ' '), 'web'), ' ')
WHERE scopes <> 'web' AND 'web' = ANY(string_to_array(scopes, ' '));

-- Only MCP used this cache. The built-in assistant checks conversation data.
DROP TABLE mcp_web_contexts;
