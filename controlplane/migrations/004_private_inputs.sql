CREATE TABLE ai_private_inputs (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_hash text NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    conversation_id bigint NOT NULL REFERENCES ai_conversations(id) ON DELETE CASCADE,
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    host_id bigint NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    tool_id bigint UNIQUE REFERENCES ai_tool_calls(id) ON DELETE CASCADE,
    purpose text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('account', 'token')),
    encrypted_input bytea,
    expires_at timestamptz NOT NULL,
    CHECK (tool_id IS NOT NULL OR encrypted_input IS NOT NULL)
);
CREATE INDEX idx_ai_private_inputs_conversation ON ai_private_inputs (conversation_id, user_id);
CREATE INDEX idx_ai_private_inputs_expiry ON ai_private_inputs (expires_at);
