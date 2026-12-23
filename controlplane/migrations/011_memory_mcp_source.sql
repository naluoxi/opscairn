-- MCP writes use the server-assigned tool call identifier and never reference
-- a Panel conversation or AI turn. Preserve all existing source invariants.
ALTER TABLE memory_entry_versions
    DROP CONSTRAINT memory_entry_versions_check,
    DROP CONSTRAINT memory_entry_versions_source_kind_check,
    ADD CONSTRAINT memory_entry_versions_check CHECK (
        (source_kind = 'manual' AND conversation_id IS NULL AND turn_id IS NULL AND tool_call_id = '')
        OR (source_kind = 'ai' AND conversation_id IS NOT NULL AND turn_id IS NOT NULL AND tool_call_id <> '')
        OR (source_kind = 'mcp' AND conversation_id IS NULL AND turn_id IS NULL AND tool_call_id ~ '^[1-9][0-9]{0,18}$')
    );
