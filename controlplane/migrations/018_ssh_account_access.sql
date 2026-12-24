-- This switch is independent of web login, terminal grants and MCP scopes.
ALTER TABLE users ADD COLUMN ssh_access_enabled boolean NOT NULL DEFAULT false;

-- Invalidate pre-upgrade SSH sessions, including their reverse listeners.
DELETE FROM ssh_gateway_sessions;
