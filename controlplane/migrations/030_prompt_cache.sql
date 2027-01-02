ALTER TABLE ai_models
    ADD COLUMN use_prompt_cache_key boolean NOT NULL DEFAULT false,
    ADD COLUMN prompt_cache_ttl text NOT NULL DEFAULT '',
    ADD CONSTRAINT ai_models_prompt_cache_key_check CHECK (
        NOT use_prompt_cache_key OR protocol IN ('responses', 'chat-completions')
    ),
    ADD CONSTRAINT ai_models_prompt_cache_ttl_check CHECK (
        prompt_cache_ttl = '' OR (protocol = 'responses' AND prompt_cache_ttl IN ('30m', '12h'))
    );
