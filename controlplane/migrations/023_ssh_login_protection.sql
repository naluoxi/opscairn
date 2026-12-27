-- This configuration has its own revision. Updating it must not restart the
-- gateway listener or invalidate the version held by established sessions.
CREATE TABLE ssh_gateway_protection (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version uuid NOT NULL,
    generation bigint NOT NULL DEFAULT 1,
    policy jsonb NOT NULL CHECK (jsonb_typeof(policy) = 'object')
);
INSERT INTO ssh_gateway_protection (version, policy)
VALUES ('00000000-0000-0000-0000-000000000001',
    '{"mode":"observe","proxy_enabled":false,"trusted_proxies":[],"exemptions":[],
      "window_minutes":10,"max_failures":5,"ban_minutes":15,"max_ban_minutes":1440,
      "repeat_days":7,"max_pending":8}');

CREATE TABLE ssh_gateway_bans (
    id uuid PRIMARY KEY DEFAULT gen_random_uuid(),
    ip inet NOT NULL,
    peer_ip inet,
    kind text NOT NULL CHECK (kind IN ('automatic', 'observed', 'manual')),
    reason text NOT NULL,
    actor text NOT NULL DEFAULT '',
    hits bigint NOT NULL DEFAULT 0 CHECK (hits >= 0),
    started_at timestamptz NOT NULL,
    expires_at timestamptz,
    ended_at timestamptz,
    end_reason text CHECK (end_reason IN ('released', 'expired', 'policy')),
    CHECK ((ended_at IS NULL) = (end_reason IS NULL)),
    CHECK (expires_at IS NOT NULL OR kind = 'manual')
);
CREATE UNIQUE INDEX ssh_gateway_bans_active ON ssh_gateway_bans (ip) WHERE ended_at IS NULL;
CREATE INDEX ssh_gateway_bans_repeat ON ssh_gateway_bans (ip, kind, started_at DESC);
CREATE INDEX ssh_gateway_bans_history ON ssh_gateway_bans (ended_at DESC, id) WHERE ended_at IS NOT NULL;
