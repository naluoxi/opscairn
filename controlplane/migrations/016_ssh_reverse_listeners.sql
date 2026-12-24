-- External listeners require an explicit server setting. For saved SSH
-- routes the operator also confirms the sshd configuration on this target.
ALTER TABLE ssh_gateway_server ADD COLUMN allow_external_listen boolean NOT NULL DEFAULT false;

CREATE TABLE ssh_gateway_listener_policies (
    connection_id bigint PRIMARY KEY REFERENCES ssh_connections(id) ON DELETE CASCADE,
    binding uuid NOT NULL,
    gateway_ports text NOT NULL CHECK (gateway_ports IN ('', 'no', 'clientspecified')),
    version uuid NOT NULL DEFAULT gen_random_uuid()
);

-- Never restore a listener from this list. Only the owning transport holds
-- the socket. The session lease bounds its visibility after a Panel crash.
CREATE TABLE ssh_gateway_listeners (
    id uuid PRIMARY KEY,
    session_id uuid NOT NULL REFERENCES ssh_gateway_sessions(id) ON DELETE CASCADE,
    address inet NOT NULL,
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    UNIQUE (session_id, address, port)
);
