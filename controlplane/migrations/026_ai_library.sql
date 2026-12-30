CREATE TABLE ai_library_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    max_bytes bigint NOT NULL DEFAULT 1073741824 CHECK (max_bytes BETWEEN 1048576 AND 1073741824),
    quota_bytes bigint NOT NULL DEFAULT 10737418240 CHECK (quota_bytes BETWEEN 1048576 AND 1099511627776),
    retention_days integer NOT NULL DEFAULT 0 CHECK (retention_days BETWEEN 0 AND 36500),
    retention_start timestamptz
);
INSERT INTO ai_library_settings DEFAULT VALUES;

CREATE TABLE ai_library_files (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL,
    media_type text NOT NULL,
    source text NOT NULL CHECK (source IN ('upload','delivery')),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 1073741824),
    origin_host bigint NOT NULL DEFAULT 0,
    object_name text UNIQUE CHECK (object_name ~ '^[0-9a-f]{32}$'),
    wrapped_key bytea,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((object_name IS NULL) = (wrapped_key IS NULL))
);
CREATE INDEX ai_library_user ON ai_library_files(user_id,created_at DESC,id DESC);

-- A file may be reused by multiple turns and conversations. Keep the
-- reference after explicit deletion so history can show a placeholder.
CREATE TABLE ai_library_refs (
    file_id bigint NOT NULL REFERENCES ai_library_files(id) ON DELETE CASCADE,
    conversation_id bigint NOT NULL REFERENCES ai_conversations(id) ON DELETE CASCADE,
    turn_id bigint REFERENCES ai_turns(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('image','attachment','delivery')),
    position integer NOT NULL DEFAULT 0,
    UNIQUE (file_id,conversation_id,turn_id,kind)
);
CREATE INDEX ai_library_turn ON ai_library_refs(turn_id);
CREATE INDEX ai_library_conversation ON ai_library_refs(conversation_id);

-- Retain deletion work across crashes, including cascading account deletes.
CREATE TABLE ai_library_gc (
    object_name text PRIMARY KEY
);
CREATE FUNCTION ai_library_enqueue() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.object_name IS NOT NULL THEN
        INSERT INTO ai_library_gc VALUES (OLD.object_name) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER ai_library_unlink AFTER DELETE OR UPDATE OF object_name ON ai_library_files
FOR EACH ROW EXECUTE FUNCTION ai_library_enqueue();

-- migrate encrypted AI files before dropping legacy storage
DROP TABLE ai_images, ai_workspace_files;
