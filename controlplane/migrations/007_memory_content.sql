-- Keep the original columns and version snapshots for lossless restores.
ALTER TABLE memory_entries DROP CONSTRAINT memory_entries_summary_check,
    ADD CONSTRAINT memory_entries_summary_check
    CHECK (length(btrim(summary)) > 0 AND octet_length(summary) <= 2048);

-- Discard vectors built from prefixes. The existing worker reindexes visible
-- entries when embeddings are enabled. Do not serve partial vectors on failure.
UPDATE memory_embedding_indexes i
SET status = 'pending', embedding = NULL, dimensions = NULL,
    claim = NULL, lease_until = NULL, failure_reason = NULL
FROM memory_entries m
WHERE m.id = i.entry_id AND m.deleted_at IS NULL
    AND octet_length(m.summary) + 1 + octet_length(m.body) > 8000;
