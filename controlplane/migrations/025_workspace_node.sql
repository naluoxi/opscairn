-- Existing nodes must acknowledge their configuration and CA bundle over mTLS.
-- Keep at most one renewal reply for an interrupted certificate replacement.
ALTER TABLE ai_workspace_node
    ADD COLUMN config_revision bigint NOT NULL DEFAULT 1,
    ADD COLUMN applied_revision bigint,
    ADD COLUMN applied_settings jsonb,
    ADD COLUMN trust_revision bigint NOT NULL DEFAULT 0 CHECK (trust_revision >= 0),
    ADD COLUMN certificate_ca_id bigint REFERENCES certificate_authorities(id),
    ADD COLUMN certificate_not_after timestamptz,
    ADD COLUMN renewal_previous text,
    ADD COLUMN renewal_ca_id bigint REFERENCES certificate_authorities(id),
    ADD COLUMN renewal_pem text;
