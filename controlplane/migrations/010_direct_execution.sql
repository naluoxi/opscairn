-- Direct operations have a workspace and a live grant, never an AI policy.
-- Keep the legacy invariants even after an AI conversation has been deleted.
ALTER TABLE execution_operations
    ADD COLUMN direct_work_id bigint,
    ALTER COLUMN mode DROP NOT NULL,
    ALTER COLUMN policy_version DROP NOT NULL,
    ADD CONSTRAINT execution_operations_origin_check CHECK (
        (direct_work_id IS NULL AND mode IS NOT NULL AND policy_version IS NOT NULL)
        OR (direct_work_id IS NOT NULL AND direct_work_id > 0
            AND conversation_id IS NULL AND tool_id IS NULL
            AND mode IS NULL AND policy_version IS NULL
            AND NOT requires_approval AND NOT mandatory AND decision = 'allowed')
    );

CREATE INDEX execution_operations_direct_unresolved
    ON execution_operations(direct_work_id, execution_session_id)
    WHERE direct_work_id IS NOT NULL AND status IN ('running', 'unknown');
