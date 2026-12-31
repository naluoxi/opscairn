ALTER TABLE ai_models
    DROP CONSTRAINT ai_models_cache_mode_check,
    ADD CONSTRAINT ai_models_cache_mode_check CHECK (
        cache_mode IN ('default', 'anthropic-auto')
        OR (protocol = 'responses' AND cache_mode = 'responses-explicit')
    );
