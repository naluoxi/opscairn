-- Access numbers are display addresses, not authorization or resource IDs.
ALTER TABLE hosts ADD COLUMN access_number bigint;
CREATE SEQUENCE host_access_number_seq OWNED BY hosts.access_number;
ALTER TABLE hosts ALTER COLUMN access_number SET DEFAULT nextval('host_access_number_seq');

-- Connection creation already holds a shared host lock for auditing.
-- Serialize allocation on a separate row to avoid lock upgrades.
CREATE TABLE ssh_access_counters (
    host_id bigint PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
    next_connection_number bigint NOT NULL DEFAULT 1 CHECK (next_connection_number > 0)
);

-- A null connection identifies the host's Agent slot. Its enrolled identity
-- can change. A deleted SSH connection leaves the host counter untouched.
CREATE TABLE ssh_access_routes (
    host_id bigint NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    connection_number bigint NOT NULL CHECK (connection_number > 0),
    ssh_connection_id bigint,
    PRIMARY KEY (host_id, connection_number),
    UNIQUE (ssh_connection_id),
    FOREIGN KEY (host_id, ssh_connection_id) REFERENCES ssh_connections(host_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX ssh_access_agent_slot ON ssh_access_routes(host_id) WHERE ssh_connection_id IS NULL;

-- Upgrade only
LOCK TABLE agents, ssh_connections IN SHARE ROW EXCLUSIVE MODE;
WITH ordered AS (
    SELECT id, row_number() OVER (ORDER BY created_at, id) AS n FROM hosts
)
UPDATE hosts SET access_number = ordered.n FROM ordered WHERE hosts.id = ordered.id;
SELECT setval('host_access_number_seq', coalesce(max(access_number), 0) + 1, false) FROM hosts;

WITH routes AS (
    SELECT host_id, min(created_at) AS created_at, NULL::bigint AS ssh_id
    FROM agents GROUP BY host_id
    UNION ALL
    SELECT host_id, created_at, id FROM ssh_connections
)
INSERT INTO ssh_access_routes(host_id, connection_number, ssh_connection_id)
SELECT host_id, row_number() OVER (PARTITION BY host_id ORDER BY created_at, ssh_id NULLS FIRST), ssh_id
FROM routes;

INSERT INTO ssh_access_counters(host_id, next_connection_number)
SELECT host_id, count(*) + 1 FROM ssh_access_routes GROUP BY host_id;
-- End upgrade

ALTER TABLE hosts ALTER COLUMN access_number SET NOT NULL,
    ADD UNIQUE (access_number), ADD CHECK (access_number > 0);

-- Cover all enrollment, import and credential-management insertion paths.
CREATE FUNCTION allocate_ssh_access_route() RETURNS trigger
    LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    n bigint;
    ssh_id bigint;
BEGIN
    INSERT INTO ssh_access_counters(host_id) VALUES (NEW.host_id) ON CONFLICT DO NOTHING;
    SELECT next_connection_number INTO STRICT n FROM ssh_access_counters
    WHERE host_id = NEW.host_id FOR UPDATE;
    IF TG_TABLE_NAME = 'agents' THEN
        IF EXISTS (SELECT FROM ssh_access_routes WHERE host_id = NEW.host_id AND ssh_connection_id IS NULL) THEN
            RETURN NEW;
        END IF;
    ELSE
        ssh_id := NEW.id;
    END IF;
    UPDATE ssh_access_counters SET next_connection_number = n + 1 WHERE host_id = NEW.host_id;
    INSERT INTO ssh_access_routes(host_id, connection_number, ssh_connection_id)
    VALUES(NEW.host_id, n, ssh_id);
    RETURN NEW;
END;
$$;

CREATE TRIGGER agent_access_number AFTER INSERT ON agents
    FOR EACH ROW EXECUTE FUNCTION allocate_ssh_access_route();
CREATE TRIGGER ssh_access_number AFTER INSERT ON ssh_connections
    FOR EACH ROW EXECUTE FUNCTION allocate_ssh_access_route();

-- Inventory only. Consumers must filter by the authenticated user's grants.
-- An ambiguous legacy Agent binding stays visible with a NULL binding so
-- that an abbreviated login cannot silently fall through to SSH.
CREATE VIEW ssh_access_targets AS
SELECT h.id AS host_id, h.name AS host_name, h.access_number,
       r.connection_number, r.ssh_connection_id, s.name AS connection_name,
       s.username AS remote_user,
       CASE WHEN r.ssh_connection_id IS NULL THEN a.identity ELSE s.trust_version::text END AS binding
FROM hosts h JOIN ssh_access_routes r ON r.host_id = h.id
LEFT JOIN ssh_connections s ON s.id = r.ssh_connection_id AND s.host_id = h.id
LEFT JOIN LATERAL (
    SELECT count(*) AS identities, CASE WHEN count(*) = 1 THEN min(id) END AS identity
    FROM agents WHERE host_id = h.id AND revoked_at IS NULL
) a ON r.ssh_connection_id IS NULL
WHERE h.removed_at IS NULL AND (s.id IS NOT NULL OR a.identities > 0);
