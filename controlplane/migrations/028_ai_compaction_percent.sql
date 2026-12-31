ALTER TABLE ai_models
    ADD COLUMN compaction_percent integer NOT NULL DEFAULT 90
    CHECK (compaction_percent BETWEEN 1 AND 99);
