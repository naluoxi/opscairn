ALTER TABLE sessions
    ADD COLUMN strong_auth_at timestamp with time zone,
    ADD COLUMN strong_auth_method text,
    ADD CONSTRAINT sessions_strong_auth_check CHECK (
        (strong_auth_at IS NULL) = (strong_auth_method IS NULL)
        AND strong_auth_method IN ('totp', 'passkey')
    );
