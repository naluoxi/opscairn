-- A single separately enrolled connector. Only digests of enrollment
-- tokens and client public keys are stored here.
CREATE TABLE ai_workspace_node (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    token_hash text,
    expires_at timestamptz,
    identity text,
    key_hash text,
    settings jsonb NOT NULL DEFAULT '{}',
    version text NOT NULL DEFAULT '',
    protocol integer NOT NULL DEFAULT 0,
    last_seen_at timestamptz
);
INSERT INTO ai_workspace_node DEFAULT VALUES;

-- A deleted chat leaves a durable tombstone until the connector confirms
-- deletion. Never derive a storage name from an externally supplied path.
CREATE TABLE ai_workspace_volumes (
    workspace_id text PRIMARY KEY CHECK (workspace_id ~ '^[0-9a-f]{32}$'),
    conversation_id bigint UNIQUE REFERENCES ai_conversations(id) ON DELETE SET NULL,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ai_workspace_cleanup ON ai_workspace_volumes(retry_at) WHERE conversation_id IS NULL;

CREATE TABLE ai_workspace_files (
    id bigint PRIMARY KEY,
    conversation_id bigint NOT NULL REFERENCES ai_conversations(id) ON DELETE CASCADE,
    name text NOT NULL,
    size_bytes integer NOT NULL CHECK (size_bytes BETWEEN 0 AND 2097152),
    encrypted_data bytea NOT NULL
);
CREATE INDEX ai_workspace_files_chat ON ai_workspace_files(conversation_id);

ALTER TABLE execution_sessions
    DROP CONSTRAINT execution_sessions_transport_check,
    DROP CONSTRAINT execution_sessions_resource_kind_check,
    ADD CONSTRAINT execution_sessions_transport_check CHECK (transport IN ('agent','ssh','database','workspace')),
    ADD CONSTRAINT execution_sessions_resource_kind_check CHECK (resource_kind IN ('host','database','workspace')),
    ADD CONSTRAINT execution_sessions_workspace_check CHECK (
        (transport='workspace') = (resource_kind='workspace')
        AND (transport<>'workspace' OR conversation_id IS NULL OR resource_id=conversation_id)
    );
