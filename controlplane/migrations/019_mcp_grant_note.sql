ALTER TABLE mcp_grants ADD COLUMN note text NOT NULL DEFAULT '' CHECK (char_length(note) <= 64);
