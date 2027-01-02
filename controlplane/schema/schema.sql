CREATE FUNCTION invalidate_account_authentication() RETURNS trigger
    LANGUAGE plpgsql
    AS $$
BEGIN
    IF NEW.password_hash IS DISTINCT FROM OLD.password_hash OR NEW.enabled IS DISTINCT FROM OLD.enabled THEN
        NEW.security_version := OLD.security_version + 1;
        NEW.security_changed_at := clock_timestamp();
    END IF;
    RETURN NEW;
END;
$$;

CREATE FUNCTION monitor_mount_usage(details jsonb) RETURNS TABLE(used_bytes numeric, total_bytes numeric, percent double precision)
    LANGUAGE sql IMMUTABLE PARALLEL SAFE
    AS $_$
    SELECT sum(used), sum(capacity), (100 * sum(used) / nullif(sum(capacity), 0))::double precision
    FROM (
        SELECT CASE WHEN d->>'total' ~ '^[0-9]{1,20}$' THEN (d->>'total')::numeric END AS capacity,
               CASE WHEN d->>'used' IS NULL THEN 0
                    WHEN d->>'used' ~ '^[0-9]{1,20}$' THEN (d->>'used')::numeric END AS used
        FROM jsonb_array_elements(CASE WHEN jsonb_typeof(details->'disks') = 'array'
                                       THEN details->'disks' ELSE '[]'::jsonb END) d
    ) sizes
    WHERE capacity > 0 AND used BETWEEN 0 AND capacity
$_$;

CREATE FUNCTION monitor_mount_percent(details jsonb) RETURNS double precision
    LANGUAGE sql IMMUTABLE STRICT PARALLEL SAFE
    AS $$
    SELECT percent FROM monitor_mount_usage(details)
$$;

CREATE TABLE account_github (
    github_id text NOT NULL,
    user_id bigint NOT NULL,
    login text NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL
);

CREATE TABLE account_passkeys (
    id text NOT NULL,
    user_id bigint NOT NULL,
    name text NOT NULL,
    rp_id text NOT NULL,
    credential jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    last_used_at timestamp with time zone,
    CONSTRAINT account_passkeys_name_check CHECK (((char_length(name) >= 1) AND (char_length(name) <= 64)))
);

CREATE TABLE agent_certificate_renewals (
    agent_id text NOT NULL,
    previous_fingerprint text NOT NULL,
    signing_ca_id bigint NOT NULL,
    certificate_pem text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE agent_certificate_status (
    agent_id text NOT NULL,
    trust_revision bigint DEFAULT 0 NOT NULL,
    certificate_ca_id bigint,
    certificate_fingerprint text DEFAULT ''::text NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT agent_certificate_status_trust_revision_check CHECK ((trust_revision >= 0))
);

CREATE TABLE agent_disk_health_latest (
    agent_id text NOT NULL,
    received_at timestamp with time zone DEFAULT now() NOT NULL,
    snapshot jsonb NOT NULL,
    stream_generation bigint
);

CREATE TABLE agent_metric_latest (
    agent_id text NOT NULL,
    sampled_at timestamp with time zone NOT NULL,
    cpu_usage double precision NOT NULL,
    memory_usage double precision NOT NULL,
    disk_usage double precision NOT NULL,
    uptime_seconds bigint NOT NULL,
    details jsonb,
    network_reported_at bigint,
    network_counter_baseline jsonb
);

CREATE TABLE agent_smart_streams (
    agent_id text NOT NULL,
    generation bigint NOT NULL,
    last_sequence bigint DEFAULT 0 NOT NULL,
    CONSTRAINT agent_smart_streams_generation_check CHECK ((generation > 0)),
    CONSTRAINT agent_smart_streams_last_sequence_check CHECK ((last_sequence >= 0))
);

CREATE TABLE agents (
    id text NOT NULL,
    host_id bigint NOT NULL,
    credential_hash text NOT NULL,
    agent_version text DEFAULT ''::text NOT NULL,
    agent_os text DEFAULT ''::text NOT NULL,
    agent_arch text DEFAULT ''::text NOT NULL,
    agent_install_method text DEFAULT ''::text NOT NULL,
    agent_hello_at timestamp with time zone,
    last_seen_at timestamp with time zone,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE ai_context_checkpoints (
    id bigint NOT NULL,
    conversation_id bigint NOT NULL,
    through_turn_id bigint NOT NULL,
    model_id bigint NOT NULL,
    encrypted_summary bytea NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    is_manual boolean,
    manual_duration_ms integer,
    CONSTRAINT ai_context_checkpoints_check CHECK (((manual_duration_ms IS NULL) OR ((is_manual IS TRUE) AND (manual_duration_ms > 0))))
);

CREATE TABLE ai_conversations (
    id bigint NOT NULL,
    user_id bigint NOT NULL,
    model_id bigint NOT NULL,
    model_version bigint NOT NULL,
    title text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    tool_version integer DEFAULT 0 NOT NULL,
    reasoning text DEFAULT ''::text NOT NULL,
    thinking_budget integer DEFAULT 0 NOT NULL,
    archived boolean DEFAULT false NOT NULL,
    title_generated boolean DEFAULT false NOT NULL,
    execution_mode text DEFAULT 'request'::text NOT NULL,
    execution_policy_version bigint DEFAULT 1 NOT NULL,
    execution_auto_resume boolean DEFAULT true NOT NULL,
    compaction_usage jsonb DEFAULT '{}'::jsonb NOT NULL,
    CONSTRAINT ai_conversations_execution_mode_check CHECK ((execution_mode = ANY (ARRAY['request'::text, 'review'::text, 'full'::text])))
);

CREATE TABLE ai_execution_notifications (
    execution_id bigint NOT NULL,
    conversation_id bigint NOT NULL,
    user_id bigint NOT NULL,
    status text NOT NULL,
    turn_id bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT ai_execution_notifications_status_check CHECK ((status = ANY (ARRAY['waiting'::text, 'pending'::text, 'delivered'::text, 'cancelled'::text])))
);

CREATE TABLE ai_models (
    id bigint NOT NULL,
    name text NOT NULL,
    protocol text NOT NULL,
    base_url text NOT NULL,
    model text NOT NULL,
    system_prompt text NOT NULL,
    chat_token_limit text DEFAULT 'max_completion_tokens'::text NOT NULL,
    max_output_tokens integer NOT NULL,
    reasoning text DEFAULT ''::text NOT NULL,
    thinking_budget integer DEFAULT 0 NOT NULL,
    cache_mode text NOT NULL,
    encrypted_key bytea NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    max_context_tokens integer DEFAULT 0 NOT NULL,
    effort_format text DEFAULT 'named'::text NOT NULL,
    supports_images boolean DEFAULT false NOT NULL,
    reasoning_capabilities jsonb,
    encrypted_proxy bytea,
    compaction_percent integer DEFAULT 90 NOT NULL,
    use_prompt_cache_key boolean DEFAULT false NOT NULL,
    prompt_cache_ttl text DEFAULT ''::text NOT NULL,
    CONSTRAINT ai_models_prompt_cache_key_check CHECK (NOT use_prompt_cache_key OR protocol IN ('responses', 'chat-completions')),
    CONSTRAINT ai_models_prompt_cache_ttl_check CHECK (prompt_cache_ttl = '' OR (protocol = 'responses' AND prompt_cache_ttl IN ('30m', '12h'))),
    CONSTRAINT ai_models_cache_mode_check CHECK (((cache_mode = ANY (ARRAY['default'::text, 'anthropic-auto'::text])) OR ((protocol = 'responses'::text) AND (cache_mode = 'responses-explicit'::text)))),
    CONSTRAINT ai_models_chat_token_limit_check CHECK ((chat_token_limit = ANY (ARRAY['max_completion_tokens'::text, 'max_tokens'::text]))),
    CONSTRAINT ai_models_compaction_percent_check CHECK (((compaction_percent >= 1) AND (compaction_percent <= 99))),
    CONSTRAINT ai_models_effort_format_check CHECK ((effort_format = ANY (ARRAY['named'::text, 'numeric'::text]))),
    CONSTRAINT ai_models_max_context_tokens_check CHECK ((max_context_tokens >= 0)),
    CONSTRAINT ai_models_max_output_tokens_check CHECK ((max_output_tokens > 0)),
    CONSTRAINT ai_models_protocol_check CHECK ((protocol = ANY (ARRAY['responses'::text, 'chat-completions'::text, 'anthropic'::text]))),
    CONSTRAINT ai_models_reasoning_capabilities_object CHECK (((reasoning_capabilities IS NULL) OR (jsonb_typeof(reasoning_capabilities) = 'object'::text)))
);

CREATE TABLE ai_personal_access_requests (
    tool_id bigint NOT NULL,
    session_hash text NOT NULL,
    decision text DEFAULT 'pending'::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    CONSTRAINT ai_personal_access_requests_decision_check CHECK ((decision = ANY (ARRAY['pending'::text, 'allowed'::text, 'denied'::text, 'cancelled'::text])))
);

CREATE TABLE ai_personal_file_grants (
    conversation_id bigint NOT NULL,
    path text NOT NULL,
    version text NOT NULL,
    directory boolean NOT NULL
);

CREATE TABLE ai_personal_memory_snapshots (
    conversation_id bigint NOT NULL,
    encrypted_snapshot bytea NOT NULL
);

CREATE TABLE ai_tool_calls (
    id bigint NOT NULL,
    turn_id bigint NOT NULL,
    call_id text NOT NULL,
    name text NOT NULL,
    status text NOT NULL,
    encrypted_arguments bytea NOT NULL,
    encrypted_result bytea,
    resource_refs jsonb DEFAULT '[]'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    steering_through_id bigint DEFAULT 0 NOT NULL,
    CONSTRAINT ai_tool_calls_status_check CHECK ((status = ANY (ARRAY['running'::text, 'completed'::text, 'failed'::text, 'interrupted'::text])))
);

CREATE TABLE ai_turns (
    id bigint NOT NULL,
    conversation_id bigint NOT NULL,
    user_id bigint NOT NULL,
    input text NOT NULL,
    output text DEFAULT ''::text NOT NULL,
    reasoning_summary text DEFAULT ''::text NOT NULL,
    status text NOT NULL,
    encrypted_native bytea,
    usage jsonb DEFAULT '{}'::jsonb NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    segments jsonb DEFAULT '[]'::jsonb NOT NULL,
    model_id bigint,
    model_version bigint,
    source text DEFAULT 'user'::text NOT NULL,
    trigger_execution_id bigint,
    accepting_inputs boolean DEFAULT true NOT NULL,
    execution_mode text,
    execution_mode_version bigint,
    workspace_references jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT ai_turns_execution_policy_check CHECK ((((execution_mode IS NULL) AND (execution_mode_version IS NULL)) OR ((execution_mode IS NOT NULL) AND (execution_mode = ANY (ARRAY['request'::text, 'review'::text, 'full'::text])) AND (execution_mode_version IS NOT NULL) AND (execution_mode_version > 0)))),
    CONSTRAINT ai_turns_source_check CHECK ((source = ANY (ARRAY['user'::text, 'execution'::text]))),
    CONSTRAINT ai_turns_status_check CHECK ((status = ANY (ARRAY['running'::text, 'completed'::text, 'failed'::text, 'cancelled'::text, 'interrupted'::text]))),
    CONSTRAINT ai_turns_workspace_references_check CHECK ((jsonb_typeof(workspace_references) = 'array'::text))
);

CREATE TABLE ai_user_messages (
    id bigint NOT NULL,
    conversation_id bigint NOT NULL,
    user_id bigint NOT NULL,
    session_hash text NOT NULL,
    request_id text NOT NULL,
    request_hash text NOT NULL,
    target_turn_id bigint NOT NULL,
    applied_turn_id bigint,
    mode text NOT NULL,
    content text NOT NULL,
    status text DEFAULT 'pending'::text NOT NULL,
    error text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    included_at timestamp with time zone,
    queued_execution_mode text,
    queued_execution_mode_version bigint,
    workspace_references jsonb DEFAULT '[]'::jsonb NOT NULL,
    CONSTRAINT ai_user_messages_check CHECK (((status <> 'included'::text) OR ((applied_turn_id IS NOT NULL) AND (included_at IS NOT NULL)))),
    CONSTRAINT ai_user_messages_content_check CHECK (((octet_length(content) <= 65536) AND ((length(btrim(content)) > 0) OR (jsonb_array_length(workspace_references) > 0)))),
    CONSTRAINT ai_user_messages_execution_policy_check CHECK ((((queued_execution_mode IS NULL) AND (queued_execution_mode_version IS NULL)) OR ((mode = 'queue'::text) AND (queued_execution_mode IS NOT NULL) AND (queued_execution_mode = ANY (ARRAY['request'::text, 'review'::text, 'full'::text])) AND (queued_execution_mode_version IS NOT NULL) AND (queued_execution_mode_version > 0)))),
    CONSTRAINT ai_user_messages_mode_check CHECK ((mode = ANY (ARRAY['steer'::text, 'queue'::text]))),
    CONSTRAINT ai_user_messages_request_hash_check CHECK ((length(request_hash) = 64)),
    CONSTRAINT ai_user_messages_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'included'::text, 'cancelled'::text, 'interrupted'::text]))),
    CONSTRAINT ai_user_messages_workspace_references_check CHECK ((jsonb_typeof(workspace_references) = 'array'::text))
);

CREATE TABLE alert_webhook_config (
    singleton boolean DEFAULT true NOT NULL,
    enabled boolean NOT NULL,
    encrypted_config bytea NOT NULL,
    version bigint NOT NULL,
    updated_by bigint,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT alert_webhook_config_singleton_check CHECK (singleton),
    CONSTRAINT alert_webhook_config_version_check CHECK ((version > 0))
);

CREATE TABLE alert_webhook_deliveries (
    event_id bigint NOT NULL,
    config_version bigint NOT NULL,
    payload bytea NOT NULL,
    status text NOT NULL,
    attempts integer DEFAULT 0 NOT NULL,
    code text DEFAULT 'pending'::text NOT NULL,
    http_status integer,
    next_attempt_at timestamp with time zone DEFAULT now() NOT NULL,
    lease_token text DEFAULT ''::text NOT NULL,
    lease_until timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    delivered_at timestamp with time zone,
    CONSTRAINT alert_webhook_deliveries_attempts_check CHECK (((attempts >= 0) AND (attempts <= 3))),
    CONSTRAINT alert_webhook_deliveries_config_version_check CHECK ((config_version > 0)),
    CONSTRAINT alert_webhook_deliveries_http_status_check CHECK (((http_status >= 100) AND (http_status <= 599))),
    CONSTRAINT alert_webhook_deliveries_payload_check CHECK (((octet_length(payload) >= 1) AND (octet_length(payload) <= 65536))),
    CONSTRAINT alert_webhook_deliveries_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'sending'::text, 'delivered'::text, 'failed'::text, 'cancelled'::text])))
);

CREATE TABLE asset_groups (
    id bigint NOT NULL,
    name text NOT NULL,
    parent_id bigint,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT asset_groups_check CHECK (((parent_id IS NULL) OR (parent_id <> id)))
);

CREATE TABLE audit_logs (
    id bigint NOT NULL,
    actor text NOT NULL,
    action text NOT NULL,
    target text DEFAULT ''::text NOT NULL,
    detail jsonb DEFAULT '{"outcome": "unknown", "version": 1}'::jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT audit_logs_detail_check CHECK (((jsonb_typeof(detail) = 'object'::text) AND (octet_length((detail)::text) <= 131072) AND (detail ? 'version'::text) AND ((detail -> 'version'::text) = '1'::jsonb) AND (detail ? 'outcome'::text) AND (jsonb_typeof((detail -> 'outcome'::text)) = 'string'::text) AND ((detail ->> 'outcome'::text) = ANY (ARRAY['requested'::text, 'dispatched'::text, 'succeeded'::text, 'failed'::text, 'denied'::text, 'unknown'::text]))))
);

CREATE TABLE auth_flows (
    id text NOT NULL,
    purpose text NOT NULL,
    user_id bigint,
    security_version bigint DEFAULT 0 NOT NULL,
    session_id text DEFAULT ''::text NOT NULL,
    payload bytea NOT NULL,
    created_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    expires_at timestamp with time zone NOT NULL
);

CREATE TABLE auth_login_settings (
    singleton boolean DEFAULT true NOT NULL,
    value jsonb NOT NULL,
    github_secret bytea,
    version bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    CONSTRAINT auth_login_settings_singleton_check CHECK (singleton),
    CONSTRAINT auth_login_settings_value_check CHECK ((jsonb_typeof(value) = 'object'::text)),
    CONSTRAINT auth_login_settings_version_check CHECK ((version > 0))
);

CREATE TABLE auth_rate_limits (
    id text NOT NULL,
    started_at timestamp with time zone NOT NULL,
    attempts integer NOT NULL
);

CREATE TABLE certificate_authorities (
    id integer NOT NULL,
    cert_pem text NOT NULL,
    key_pem text NOT NULL,
    revoked_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);

CREATE TABLE certificate_authority_lifecycle (
    singleton boolean DEFAULT true NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    phase text DEFAULT 'stable'::text NOT NULL,
    active_ca_id bigint,
    next_ca_id bigint,
    previous_ca_id bigint,
    CONSTRAINT certificate_authority_lifecycle_phase_check CHECK ((phase = ANY (ARRAY['stable'::text, 'preparing'::text, 'transition'::text, 'retiring'::text]))),
    CONSTRAINT certificate_authority_lifecycle_revision_check CHECK ((revision > 0)),
    CONSTRAINT certificate_authority_lifecycle_singleton_check CHECK (singleton),
    CONSTRAINT certificate_authority_phase_check CHECK ((((phase = 'stable'::text) AND (next_ca_id IS NULL) AND (previous_ca_id IS NULL)) OR ((phase = 'preparing'::text) AND (active_ca_id IS NOT NULL) AND (next_ca_id IS NOT NULL) AND (previous_ca_id IS NULL)) OR ((phase = ANY (ARRAY['transition'::text, 'retiring'::text])) AND (active_ca_id IS NOT NULL) AND (next_ca_id IS NULL) AND (previous_ca_id IS NOT NULL))))
);

CREATE TABLE credentials (
    id bigint NOT NULL,
    name text DEFAULT ''::text NOT NULL,
    username text DEFAULT ''::text NOT NULL,
    kind text NOT NULL,
    ciphertext bytea NOT NULL,
    shared boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT credentials_kind_check CHECK ((kind = ANY (ARRAY['ssh_password'::text, 'ssh_private_key'::text])))
);

CREATE TABLE database_connections (
    id bigint NOT NULL,
    name text NOT NULL,
    engine text NOT NULL,
    address text NOT NULL,
    port integer NOT NULL,
    database_name text NOT NULL,
    username text NOT NULL,
    tls_mode text NOT NULL,
    credential_id bigint NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    archived boolean DEFAULT false NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    oracle_mode text DEFAULT ''::text NOT NULL,
    oracle_client_profile text DEFAULT ''::text NOT NULL,
    jdbc_driver_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT database_connections_engine_check CHECK ((engine = ANY (ARRAY['postgres'::text, 'mysql'::text, 'mariadb'::text, 'oracle'::text]))),
    CONSTRAINT database_connections_jdbc_driver_check CHECK ((length(jdbc_driver_id) <= 128)),
    CONSTRAINT database_connections_oracle_check CHECK ((((engine <> 'oracle'::text) AND (oracle_mode = ''::text) AND (oracle_client_profile = ''::text)) OR ((engine = 'oracle'::text) AND (((oracle_mode = 'thin'::text) AND (oracle_client_profile = ''::text)) OR ((oracle_mode = 'thick'::text) AND (oracle_client_profile <> ''::text)))))),
    CONSTRAINT database_connections_port_check CHECK (((port >= 1) AND (port <= 65535))),
    CONSTRAINT database_connections_tls_mode_check CHECK ((tls_mode = ANY (ARRAY['verify-full'::text, 'require'::text, 'disable'::text])))
);

CREATE TABLE database_credentials (
    id bigint NOT NULL,
    ciphertext bytea NOT NULL
);

CREATE TABLE database_executions (
    id bigint NOT NULL,
    connection_id bigint NOT NULL,
    user_id bigint NOT NULL,
    session_hash text NOT NULL,
    connection_version bigint NOT NULL,
    sql_ciphertext bytea NOT NULL,
    sql_sha256 text NOT NULL,
    status text DEFAULT 'prepared'::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone DEFAULT (now() + '00:05:00'::interval) NOT NULL,
    finished_at timestamp with time zone,
    result_summary jsonb,
    dispatched_at timestamp with time zone,
    guarded_query boolean DEFAULT false NOT NULL,
    CONSTRAINT database_executions_status_check CHECK ((status = ANY (ARRAY['prepared'::text, 'running'::text, 'succeeded'::text, 'failed'::text, 'unknown'::text, 'expired'::text])))
);

CREATE TABLE database_grants (
    connection_id bigint NOT NULL,
    user_id bigint NOT NULL,
    execute_sql boolean DEFAULT false NOT NULL
);

CREATE TABLE database_query_workspaces (
    user_id bigint NOT NULL,
    connection_id bigint NOT NULL,
    revision bigint NOT NULL,
    ciphertext bytea NOT NULL,
    CONSTRAINT database_query_workspaces_revision_check CHECK ((revision > 0))
);

CREATE TABLE disk_health_samples (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    agent_id text NOT NULL,
    device_id text NOT NULL,
    policy_revision bigint NOT NULL,
    family text NOT NULL,
    observed_at timestamp with time zone NOT NULL,
    received_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    disk jsonb NOT NULL,
    stream_generation bigint,
    sample_sequence bigint,
    CONSTRAINT disk_health_samples_check CHECK ((expires_at > observed_at)),
    CONSTRAINT disk_health_samples_device_id_check CHECK ((device_id ~ '^[a-f0-9]{64}$'::text)),
    CONSTRAINT disk_health_samples_family_check CHECK ((family = ANY (ARRAY['full'::text, 'temperature'::text, 'gap'::text, 'temperature_gap'::text]))),
    CONSTRAINT disk_health_samples_policy_revision_check CHECK ((policy_revision > 0)),
    CONSTRAINT disk_health_samples_sequence_check CHECK ((((stream_generation IS NULL) OR (stream_generation > 0)) AND ((sample_sequence IS NULL) OR ((stream_generation IS NOT NULL) AND (sample_sequence > 0)))))
);

CREATE TABLE enrollment_tokens (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    token_hash text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    used_at timestamp with time zone,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone
);

CREATE TABLE execution_operations (
    id bigint NOT NULL,
    user_id bigint NOT NULL,
    session_hash text NOT NULL,
    conversation_id bigint,
    tool_id bigint,
    execution_session_id bigint,
    action text NOT NULL,
    encrypted_request bytea NOT NULL,
    request_sha256 text NOT NULL,
    mode text NOT NULL,
    policy_version bigint NOT NULL,
    session_revision bigint DEFAULT 0 NOT NULL,
    requires_approval boolean NOT NULL,
    mandatory boolean NOT NULL,
    reason text NOT NULL,
    decision text NOT NULL,
    status text NOT NULL,
    encrypted_result bytea,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    started_at timestamp with time zone,
    finished_at timestamp with time zone,
    undo_of_operation_id bigint,
    undo_request_id uuid,
    stop_requested_by text DEFAULT ''::text NOT NULL,
    stop_reported_status text DEFAULT ''::text NOT NULL,
    CONSTRAINT execution_operations_decision_check CHECK ((decision = ANY (ARRAY['pending'::text, 'allowed'::text, 'denied'::text, 'expired'::text, 'cancelled'::text]))),
    CONSTRAINT execution_operations_mode_check CHECK ((mode = ANY (ARRAY['request'::text, 'review'::text, 'full'::text]))),
    CONSTRAINT execution_operations_status_check CHECK ((status = ANY (ARRAY['prepared'::text, 'running'::text, 'completed'::text, 'failed'::text, 'unknown'::text, 'cancelled'::text]))),
    CONSTRAINT execution_operations_stop_requested_by_check CHECK ((stop_requested_by = ANY (ARRAY[''::text, 'user'::text, 'model'::text])))
);

CREATE TABLE execution_reviews (
    operation_id bigint NOT NULL,
    model_id bigint,
    model_version bigint DEFAULT 0 NOT NULL,
    settings_version bigint DEFAULT 0 NOT NULL,
    status text NOT NULL,
    risk text DEFAULT 'unknown'::text NOT NULL,
    encrypted_result bytea,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    finished_at timestamp with time zone,
    CONSTRAINT execution_reviews_risk_check CHECK ((risk = ANY (ARRAY['low'::text, 'medium'::text, 'high'::text, 'unknown'::text]))),
    CONSTRAINT execution_reviews_status_check CHECK ((status = ANY (ARRAY['reviewing'::text, 'approved'::text, 'ask'::text, 'failed'::text, 'unconfigured'::text])))
);

CREATE TABLE execution_sessions (
    id bigint NOT NULL,
    user_id bigint NOT NULL,
    session_hash text NOT NULL,
    conversation_id bigint,
    transport text NOT NULL,
    resource_kind text NOT NULL,
    resource_id bigint NOT NULL,
    encrypted_binding bytea NOT NULL,
    state text NOT NULL,
    revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT execution_sessions_resource_kind_check CHECK ((resource_kind = ANY (ARRAY['host'::text, 'database'::text]))),
    CONSTRAINT execution_sessions_state_check CHECK ((state = ANY (ARRAY['opening'::text, 'active'::text, 'lost'::text, 'closed'::text]))),
    CONSTRAINT execution_sessions_transport_check CHECK ((transport = ANY (ARRAY['agent'::text, 'ssh'::text, 'database'::text])))
);

CREATE TABLE gateway_paths (
    ssh_target_id bigint,
    database_target_id bigint,
    ssh_gateway_id bigint,
    agent_gateway_host_id bigint,
    CONSTRAINT gateway_paths_check CHECK ((num_nonnulls(ssh_target_id, database_target_id) = 1)),
    CONSTRAINT gateway_paths_check1 CHECK ((num_nonnulls(ssh_gateway_id, agent_gateway_host_id) = 1)),
    CONSTRAINT gateway_paths_check2 CHECK (((ssh_target_id IS NULL) OR (ssh_gateway_id IS NULL) OR (ssh_target_id <> ssh_gateway_id)))
);

CREATE TABLE host_grants (
    user_id bigint NOT NULL,
    host_id bigint NOT NULL,
    agent_terminal boolean DEFAULT false NOT NULL,
    vnc_desktop boolean DEFAULT false NOT NULL,
    rdp_desktop boolean DEFAULT false NOT NULL,
    docker_view boolean DEFAULT false NOT NULL,
    docker_logs boolean DEFAULT false NOT NULL,
    docker_control boolean DEFAULT false NOT NULL
);

CREATE TABLE hosts (
    id bigint NOT NULL,
    name text NOT NULL,
    group_id bigint,
    address text DEFAULT ''::text NOT NULL,
    description text DEFAULT ''::text NOT NULL,
    icon_key text DEFAULT ''::text NOT NULL,
    allow_personal_space_mount boolean DEFAULT false NOT NULL,
    smart_enabled boolean DEFAULT false NOT NULL,
    smart_revision bigint DEFAULT 1 NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    removed_at timestamp with time zone
);

CREATE TABLE jdbc_download_settings (
    singleton boolean DEFAULT true NOT NULL,
    repository text NOT NULL,
    encrypted_proxy bytea,
    version bigint NOT NULL,
    updated_by bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT jdbc_download_settings_singleton_check CHECK (singleton),
    CONSTRAINT jdbc_download_settings_version_check CHECK ((version > 0))
);

CREATE TABLE memory_embedding_indexes (
    entry_id bigint NOT NULL,
    entry_version bigint NOT NULL,
    config_version bigint NOT NULL,
    status text NOT NULL,
    embedding text,
    dimensions integer,
    claim bigint,
    lease_until timestamp with time zone,
    failure_reason text,
    CONSTRAINT memory_embedding_indexes_check CHECK (((embedding IS NULL) = (dimensions IS NULL))),
    CONSTRAINT memory_embedding_indexes_check1 CHECK (((status = 'processing'::text) = ((claim IS NOT NULL) AND (lease_until IS NOT NULL)))),
    CONSTRAINT memory_embedding_indexes_check2 CHECK (((status <> 'ready'::text) OR (embedding IS NOT NULL))),
    CONSTRAINT memory_embedding_indexes_check3 CHECK ((((status = 'failed'::text) AND (failure_reason = ANY (ARRAY['provider_failed'::text, 'dimension_mismatch'::text]))) OR (failure_reason IS NULL))),
    CONSTRAINT memory_embedding_indexes_config_version_check CHECK ((config_version > 0)),
    CONSTRAINT memory_embedding_indexes_entry_version_check CHECK ((entry_version > 0)),
    CONSTRAINT memory_embedding_indexes_status_check CHECK ((status = ANY (ARRAY['pending'::text, 'processing'::text, 'ready'::text, 'failed'::text])))
);

CREATE TABLE memory_embedding_rebuild_targets (
    entry_id bigint NOT NULL,
    entry_version bigint NOT NULL,
    config_version bigint NOT NULL,
    batch_id bigint NOT NULL,
    outcome text,
    CONSTRAINT memory_embedding_rebuild_targets_batch_id_check CHECK ((batch_id > 0)),
    CONSTRAINT memory_embedding_rebuild_targets_config_version_check CHECK ((config_version > 0)),
    CONSTRAINT memory_embedding_rebuild_targets_entry_version_check CHECK ((entry_version > 0)),
    CONSTRAINT memory_embedding_rebuild_targets_outcome_check CHECK ((outcome = ANY (ARRAY['ready'::text, 'provider_failed'::text, 'dimension_mismatch'::text])))
);

CREATE TABLE memory_entries (
    id bigint NOT NULL,
    kind text NOT NULL,
    owner_id bigint NOT NULL,
    host_id bigint,
    summary text NOT NULL,
    body text DEFAULT ''::text NOT NULL,
    fact_type text DEFAULT 'fact'::text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    source jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    deleted_at timestamp with time zone,
    CONSTRAINT memory_entries_body_check CHECK ((octet_length(body) <= 16384)),
    CONSTRAINT memory_entries_check CHECK ((((kind = 'machine'::text) AND (host_id IS NOT NULL)) OR ((kind <> 'machine'::text) AND (host_id IS NULL)))),
    CONSTRAINT memory_entries_fact_type_check CHECK ((fact_type = ANY (ARRAY['fact'::text, 'historical'::text, 'hypothesis'::text]))),
    CONSTRAINT memory_entries_kind_check CHECK ((kind = ANY (ARRAY['machine'::text, 'personal'::text, 'environment'::text]))),
    CONSTRAINT memory_entries_source_check CHECK ((jsonb_typeof(source) = 'object'::text)),
    CONSTRAINT memory_entries_summary_check CHECK (((length(btrim(summary)) > 0) AND (octet_length(summary) <= 2048))),
    CONSTRAINT memory_entries_version_check CHECK ((version > 0))
);

CREATE TABLE memory_entry_hosts (
    entry_id bigint NOT NULL,
    host_id bigint NOT NULL
);

CREATE TABLE memory_entry_versions (
    entry_id bigint NOT NULL,
    version bigint NOT NULL,
    action text NOT NULL,
    actor_id bigint,
    actor_name text NOT NULL,
    snapshot jsonb NOT NULL,
    source_kind text NOT NULL,
    conversation_id bigint,
    turn_id bigint,
    tool_call_id text DEFAULT ''::text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_entry_versions_action_check CHECK ((action = ANY (ARRAY['created'::text, 'updated'::text, 'deleted'::text, 'restored'::text, 'shared'::text]))),
    CONSTRAINT memory_entry_versions_check CHECK ((((source_kind = 'manual'::text) AND (conversation_id IS NULL) AND (turn_id IS NULL) AND (tool_call_id = ''::text)) OR ((source_kind = 'ai'::text) AND (conversation_id IS NOT NULL) AND (turn_id IS NOT NULL) AND (tool_call_id <> ''::text)))),
    CONSTRAINT memory_entry_versions_snapshot_check CHECK ((jsonb_typeof(snapshot) = 'object'::text)),
    CONSTRAINT memory_entry_versions_source_kind_check CHECK ((source_kind = ANY (ARRAY['manual'::text, 'ai'::text]))),
    CONSTRAINT memory_entry_versions_version_check CHECK ((version > 0))
);

CREATE TABLE memory_mutations (
    actor_id bigint NOT NULL,
    request_key text NOT NULL,
    request_hash text NOT NULL,
    entry_id bigint NOT NULL,
    result jsonb NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT memory_mutations_request_hash_check CHECK ((length(request_hash) = 64)),
    CONSTRAINT memory_mutations_result_check CHECK ((jsonb_typeof(result) = 'object'::text))
);

CREATE TABLE memory_readers (
    entry_id bigint NOT NULL,
    user_id bigint NOT NULL
);

CREATE TABLE monitor_alert_events (
    id bigint NOT NULL,
    incident_id bigint NOT NULL,
    host_id bigint NOT NULL,
    host_name text NOT NULL,
    agent_id text NOT NULL,
    kind text NOT NULL,
    phase text NOT NULL,
    reason text NOT NULL,
    value double precision,
    threshold double precision NOT NULL,
    recovery_threshold double precision NOT NULL,
    hold_seconds integer NOT NULL,
    rule_version bigint NOT NULL,
    sampled_at timestamp with time zone,
    occurred_at timestamp with time zone NOT NULL,
    notification_suppressed boolean DEFAULT false NOT NULL,
    maintenance_version bigint,
    device_id text DEFAULT ''::text NOT NULL,
    exact_value text,
    unit text DEFAULT ''::text NOT NULL,
    CONSTRAINT monitor_alert_events_check CHECK ((((phase = 'firing'::text) AND (reason = ANY (ARRAY['threshold_exceeded'::text, 'data_timeout'::text, 'maintenance_ended'::text]))) OR ((phase = 'recovered'::text) AND (reason = 'recovered'::text)) OR ((phase = 'closed'::text) AND (reason = ANY (ARRAY['policy_changed'::text, 'source_changed'::text, 'source_removed'::text]))))),
    CONSTRAINT monitor_alert_events_maintenance_version_check CHECK ((maintenance_version > 0)),
    CONSTRAINT monitor_alert_events_phase_check CHECK ((phase = ANY (ARRAY['firing'::text, 'recovered'::text, 'closed'::text]))),
    CONSTRAINT monitor_alert_events_reason_check CHECK ((reason = ANY (ARRAY['threshold_exceeded'::text, 'data_timeout'::text, 'recovered'::text, 'policy_changed'::text, 'source_changed'::text, 'source_removed'::text, 'maintenance_ended'::text])))
);

CREATE TABLE monitor_alert_host_rules (
    host_id bigint NOT NULL,
    kind text NOT NULL,
    version bigint NOT NULL,
    inherited boolean DEFAULT false NOT NULL,
    enabled boolean NOT NULL,
    threshold double precision NOT NULL,
    recovery_threshold double precision NOT NULL,
    hold_seconds integer NOT NULL,
    updated_by bigint,
    updated_at timestamp with time zone NOT NULL,
    CONSTRAINT monitor_alert_host_rules_check CHECK ((((kind = 'agent_data_timeout'::text) AND ((threshold >= (10)::double precision) AND (threshold <= (3600)::double precision)) AND (recovery_threshold >= (1)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['cpu'::text, 'memory'::text, 'root_disk'::text])) AND (threshold > (0)::double precision) AND (threshold <= (100)::double precision) AND (recovery_threshold >= (0)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['smart_health'::text, 'smart_self_test'::text])) AND (threshold = (1)::double precision) AND (recovery_threshold = (0)::double precision)) OR ((kind = 'smart_temperature'::text) AND (threshold > (0)::double precision) AND (threshold <= (200)::double precision) AND (recovery_threshold >= (0)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['smart_life'::text, 'smart_spare'::text])) AND (threshold >= (0)::double precision) AND (threshold < (100)::double precision) AND (recovery_threshold > threshold) AND (recovery_threshold <= (100)::double precision)) OR ((kind = ANY (ARRAY['smart_media_errors'::text, 'smart_reallocated'::text, 'smart_pending_sectors'::text, 'smart_uncorrectable'::text, 'smart_crc'::text])) AND ((threshold >= (1)::double precision) AND (threshold <= (1000000000)::double precision)) AND (threshold = (trunc((threshold)::numeric))::double precision) AND (recovery_threshold = (0)::double precision)))),
    CONSTRAINT monitor_alert_host_rules_hold_seconds_check CHECK (((hold_seconds >= 0) AND (hold_seconds <= 3600))),
    CONSTRAINT monitor_alert_host_rules_version_check CHECK ((version > 0))
);

CREATE TABLE monitor_alert_incidents (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    host_name text NOT NULL,
    agent_id text NOT NULL,
    kind text NOT NULL,
    rule_version bigint NOT NULL,
    threshold double precision NOT NULL,
    recovery_threshold double precision NOT NULL,
    hold_seconds integer NOT NULL,
    state text NOT NULL,
    opened_at timestamp with time zone NOT NULL,
    closed_at timestamp with time zone,
    close_reason text,
    device_id text DEFAULT ''::text NOT NULL,
    CONSTRAINT monitor_alert_incidents_check CHECK ((((state = 'active'::text) AND (closed_at IS NULL) AND (close_reason IS NULL)) OR ((state <> 'active'::text) AND (closed_at IS NOT NULL) AND (close_reason IS NOT NULL)))),
    CONSTRAINT monitor_alert_incidents_state_check CHECK ((state = ANY (ARRAY['active'::text, 'recovered'::text, 'closed'::text])))
);

CREATE TABLE monitor_alert_maintenance (
    host_id bigint NOT NULL,
    version bigint NOT NULL,
    started_at timestamp with time zone NOT NULL,
    ends_at timestamp with time zone NOT NULL,
    ended_at timestamp with time zone,
    started_by bigint,
    operator_name text NOT NULL,
    reason text DEFAULT ''::text NOT NULL,
    resume_pending boolean DEFAULT true NOT NULL,
    CONSTRAINT monitor_alert_maintenance_check CHECK ((ends_at > started_at)),
    CONSTRAINT monitor_alert_maintenance_check1 CHECK (((ended_at IS NULL) OR (ended_at >= started_at))),
    CONSTRAINT monitor_alert_maintenance_reason_check CHECK ((char_length(reason) <= 240)),
    CONSTRAINT monitor_alert_maintenance_version_check CHECK ((version > 0))
);

CREATE TABLE monitor_alert_rules (
    kind text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    enabled boolean DEFAULT false NOT NULL,
    threshold double precision NOT NULL,
    recovery_threshold double precision NOT NULL,
    hold_seconds integer NOT NULL,
    updated_by bigint,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT monitor_alert_rules_check CHECK ((((kind = 'agent_data_timeout'::text) AND ((threshold >= (10)::double precision) AND (threshold <= (3600)::double precision)) AND (recovery_threshold >= (1)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['cpu'::text, 'memory'::text, 'root_disk'::text])) AND (threshold > (0)::double precision) AND (threshold <= (100)::double precision) AND (recovery_threshold >= (0)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['smart_health'::text, 'smart_self_test'::text])) AND (threshold = (1)::double precision) AND (recovery_threshold = (0)::double precision)) OR ((kind = 'smart_temperature'::text) AND (threshold > (0)::double precision) AND (threshold <= (200)::double precision) AND (recovery_threshold >= (0)::double precision) AND (recovery_threshold < threshold)) OR ((kind = ANY (ARRAY['smart_life'::text, 'smart_spare'::text])) AND (threshold >= (0)::double precision) AND (threshold < (100)::double precision) AND (recovery_threshold > threshold) AND (recovery_threshold <= (100)::double precision)) OR ((kind = ANY (ARRAY['smart_media_errors'::text, 'smart_reallocated'::text, 'smart_pending_sectors'::text, 'smart_uncorrectable'::text, 'smart_crc'::text])) AND ((threshold >= (1)::double precision) AND (threshold <= (1000000000)::double precision)) AND (threshold = (trunc((threshold)::numeric))::double precision) AND (recovery_threshold = (0)::double precision)))),
    CONSTRAINT monitor_alert_rules_hold_seconds_check CHECK (((hold_seconds >= 0) AND (hold_seconds <= 3600))),
    CONSTRAINT monitor_alert_rules_kind_check CHECK ((kind = ANY (ARRAY['agent_data_timeout'::text, 'cpu'::text, 'memory'::text, 'root_disk'::text, 'smart_health'::text, 'smart_temperature'::text, 'smart_media_errors'::text, 'smart_reallocated'::text, 'smart_pending_sectors'::text, 'smart_uncorrectable'::text, 'smart_crc'::text, 'smart_life'::text, 'smart_spare'::text, 'smart_self_test'::text]))),
    CONSTRAINT monitor_alert_rules_version_check CHECK ((version > 0))
);

CREATE TABLE monitor_alert_states (
    host_id bigint NOT NULL,
    kind text NOT NULL,
    agent_id text NOT NULL,
    rule_version bigint NOT NULL,
    pending_since timestamp with time zone,
    last_sample_at timestamp with time zone,
    last_metric_id bigint DEFAULT 0 NOT NULL,
    last_value double precision,
    incident_id bigint,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    device_id text DEFAULT ''::text NOT NULL,
    smart_data jsonb
);

CREATE TABLE personal_space_mounts (
    id text NOT NULL,
    user_id bigint NOT NULL,
    host_id bigint NOT NULL,
    agent_id text NOT NULL,
    node_id integer NOT NULL,
    state text NOT NULL,
    path text DEFAULT ''::text NOT NULL,
    code text DEFAULT ''::text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT personal_space_mounts_node_id_check CHECK (((node_id >= 0) AND (node_id <= 1023))),
    CONSTRAINT personal_space_mounts_state_check CHECK ((state = ANY (ARRAY['mounting'::text, 'mounted'::text, 'unmounting'::text, 'unmounted'::text, 'busy'::text, 'failed'::text])))
);

CREATE TABLE personal_spaces (
    user_id bigint NOT NULL,
    capacity_bytes bigint,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT personal_spaces_capacity_bytes_check CHECK (((capacity_bytes >= 268435456) AND (capacity_bytes <= '17592186044416'::bigint)))
);

CREATE TABLE public_monitor_nodes (
    host_id bigint NOT NULL,
    public_key text NOT NULL,
    public_name text NOT NULL,
    "position" integer NOT NULL,
    CONSTRAINT public_monitor_nodes_position_check CHECK (("position" >= 0))
);

CREATE TABLE public_monitor_settings (
    singleton boolean DEFAULT true NOT NULL,
    enabled boolean DEFAULT false NOT NULL,
    version bigint DEFAULT 0 NOT NULL,
    CONSTRAINT public_monitor_settings_singleton_check CHECK (singleton)
);

CREATE TABLE public_monitor_wallpapers (
    slot text NOT NULL,
    media_id text NOT NULL,
    media_type text NOT NULL,
    content bytea NOT NULL,
    CONSTRAINT public_monitor_wallpapers_slot_check CHECK ((slot = ANY (ARRAY['desktop'::text, 'mobile'::text])))
);

CREATE TABLE rdp_connection_grants (
    user_id bigint NOT NULL,
    host_id bigint NOT NULL,
    connection_id bigint NOT NULL
);

CREATE TABLE rdp_desktops (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    name text DEFAULT 'RDP'::text NOT NULL,
    address text NOT NULL,
    port integer NOT NULL,
    username text NOT NULL,
    domain text DEFAULT ''::text NOT NULL,
    password_ciphertext bytea NOT NULL,
    certificate_sha256 text NOT NULL,
    ssh_gateway_id bigint,
    agent_gateway_host_id bigint,
    version uuid NOT NULL,
    CONSTRAINT rdp_desktops_certificate_sha256_check CHECK (((certificate_sha256 = ''::text) OR (certificate_sha256 ~ '^[0-9a-f]{64}$'::text))),
    CONSTRAINT rdp_desktops_check CHECK ((num_nonnulls(ssh_gateway_id, agent_gateway_host_id) <= 1)),
    CONSTRAINT rdp_desktops_port_check CHECK (((port >= 1) AND (port <= 65535)))
);

CREATE TABLE sessions (
    id text NOT NULL,
    user_id bigint NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    last_seen_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    strong_auth_at timestamp with time zone,
    strong_auth_method text,
    CONSTRAINT sessions_strong_auth_check CHECK (
        (strong_auth_at IS NULL) = (strong_auth_method IS NULL)
        AND strong_auth_method IN ('totp', 'passkey')
    )
);

CREATE TABLE ssh_connection_grants (
    user_id bigint NOT NULL,
    host_id bigint NOT NULL,
    connection_id bigint NOT NULL
);

CREATE TABLE ssh_connections (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    name text NOT NULL,
    address text NOT NULL,
    port integer NOT NULL,
    username text NOT NULL,
    credential_id bigint NOT NULL,
    host_key_sha256 text NOT NULL,
    host_key_algorithm text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    trust_version uuid DEFAULT gen_random_uuid() NOT NULL,
    CONSTRAINT ssh_connections_port_check CHECK (((port >= 1) AND (port <= 65535)))
);

CREATE TABLE system_settings (
    key text NOT NULL,
    value jsonb NOT NULL,
    version bigint NOT NULL,
    updated_by bigint NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT system_settings_version_check CHECK ((version > 0))
);

CREATE TABLE user_ai_preferences (
    user_id bigint NOT NULL,
    running_input_mode text DEFAULT 'steer'::text NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT user_ai_preferences_running_input_mode_check CHECK ((running_input_mode = ANY (ARRAY['steer'::text, 'queue'::text]))),
    CONSTRAINT user_ai_preferences_version_check CHECK ((version > 0))
);

CREATE TABLE user_appearance (
    user_id bigint NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    page_mask_opacity integer DEFAULT 80 NOT NULL,
    workspace_mask_opacity integer DEFAULT 80 NOT NULL,
    terminal_mask_opacity integer DEFAULT 80 NOT NULL,
    page_text_opacity integer DEFAULT 100 NOT NULL,
    workspace_text_opacity integer DEFAULT 100 NOT NULL,
    terminal_text_opacity integer DEFAULT 100 NOT NULL,
    primary_color text DEFAULT ''::text NOT NULL,
    mobile_page_mask_opacity integer DEFAULT 80 NOT NULL,
    mobile_workspace_mask_opacity integer DEFAULT 80 NOT NULL,
    mobile_terminal_mask_opacity integer DEFAULT 80 NOT NULL,
    mobile_page_text_opacity integer DEFAULT 100 NOT NULL,
    mobile_workspace_text_opacity integer DEFAULT 100 NOT NULL,
    mobile_terminal_text_opacity integer DEFAULT 100 NOT NULL,
    CONSTRAINT user_appearance_mobile_page_mask_opacity_check CHECK (((mobile_page_mask_opacity >= 0) AND (mobile_page_mask_opacity <= 100))),
    CONSTRAINT user_appearance_mobile_page_text_opacity_check CHECK (((mobile_page_text_opacity >= 0) AND (mobile_page_text_opacity <= 100))),
    CONSTRAINT user_appearance_mobile_terminal_mask_opacity_check CHECK (((mobile_terminal_mask_opacity >= 0) AND (mobile_terminal_mask_opacity <= 100))),
    CONSTRAINT user_appearance_mobile_terminal_text_opacity_check CHECK (((mobile_terminal_text_opacity >= 0) AND (mobile_terminal_text_opacity <= 100))),
    CONSTRAINT user_appearance_mobile_workspace_mask_opacity_check CHECK (((mobile_workspace_mask_opacity >= 0) AND (mobile_workspace_mask_opacity <= 100))),
    CONSTRAINT user_appearance_mobile_workspace_text_opacity_check CHECK (((mobile_workspace_text_opacity >= 0) AND (mobile_workspace_text_opacity <= 100))),
    CONSTRAINT user_appearance_page_mask_opacity_check CHECK (((page_mask_opacity >= 0) AND (page_mask_opacity <= 100))),
    CONSTRAINT user_appearance_page_text_opacity_check CHECK (((page_text_opacity >= 0) AND (page_text_opacity <= 100))),
    CONSTRAINT user_appearance_primary_color_check CHECK (((primary_color = ''::text) OR (primary_color ~ '^#[0-9a-f]{6}$'::text))),
    CONSTRAINT user_appearance_terminal_mask_opacity_check CHECK (((terminal_mask_opacity >= 0) AND (terminal_mask_opacity <= 100))),
    CONSTRAINT user_appearance_terminal_text_opacity_check CHECK (((terminal_text_opacity >= 0) AND (terminal_text_opacity <= 100))),
    CONSTRAINT user_appearance_version_check CHECK ((version > 0)),
    CONSTRAINT user_appearance_workspace_mask_opacity_check CHECK (((workspace_mask_opacity >= 0) AND (workspace_mask_opacity <= 100))),
    CONSTRAINT user_appearance_workspace_text_opacity_check CHECK (((workspace_text_opacity >= 0) AND (workspace_text_opacity <= 100)))
);

CREATE TABLE user_appearance_media (
    user_id bigint NOT NULL,
    slot text NOT NULL,
    id uuid NOT NULL,
    media_type text NOT NULL,
    width integer NOT NULL,
    height integer NOT NULL,
    data bytea NOT NULL,
    CONSTRAINT user_appearance_media_check CHECK ((((width)::bigint * height) <= 4000000)),
    CONSTRAINT user_appearance_media_check1 CHECK (((slot <> 'avatar'::text) OR ((width <= 512) AND (height <= 512) AND (media_type = 'image/png'::text)))),
    CONSTRAINT user_appearance_media_check2 CHECK (((octet_length(data) >= 1) AND (octet_length(data) <=
CASE
    WHEN (slot = 'avatar'::text) THEN 1048576
    ELSE 3145728
END))),
    CONSTRAINT user_appearance_media_height_check CHECK (((height >= 1) AND (height <= 2560))),
    CONSTRAINT user_appearance_media_media_type_check CHECK ((media_type = ANY (ARRAY['image/png'::text, 'image/jpeg'::text]))),
    CONSTRAINT user_appearance_media_slot_check CHECK ((slot = ANY (ARRAY['avatar'::text, 'page'::text, 'workspace'::text, 'terminal'::text, 'mobile_page'::text, 'mobile_workspace'::text, 'mobile_terminal'::text]))),
    CONSTRAINT user_appearance_media_width_check CHECK (((width >= 1) AND (width <= 2560)))
);

CREATE TABLE user_asset_orders (
    user_id bigint NOT NULL,
    kind text NOT NULL,
    asset_ids bigint[] NOT NULL,
    CONSTRAINT user_asset_orders_kind_check CHECK ((kind = ANY (ARRAY['hosts'::text, 'databases'::text])))
);

CREATE TABLE user_locale_preferences (
    user_id bigint NOT NULL,
    locale text NOT NULL,
    CONSTRAINT user_locale_preferences_locale_check CHECK ((locale = ANY (ARRAY['zh-CN'::text, 'en-US'::text, 'zh-TW'::text, 'ja-JP'::text, 'ko-KR'::text, 'es-ES'::text, 'pt-BR'::text, 'fr-FR'::text, 'de-DE'::text])))
);

CREATE TABLE user_preferences (
    user_id bigint NOT NULL,
    terminal_font_family text DEFAULT 'hack'::text NOT NULL,
    terminal_font_size integer DEFAULT 13 NOT NULL,
    version bigint DEFAULT 1 NOT NULL,
    CONSTRAINT user_preferences_terminal_font_family_check CHECK ((terminal_font_family = ANY (ARRAY['hack'::text, 'fira-code'::text, 'jetbrains-mono'::text]))),
    CONSTRAINT user_preferences_terminal_font_size_check CHECK (((terminal_font_size >= 10) AND (terminal_font_size <= 32))),
    CONSTRAINT user_preferences_version_check CHECK ((version > 0))
);

CREATE TABLE users (
    id bigint NOT NULL,
    username text NOT NULL,
    nickname text DEFAULT ''::text NOT NULL,
    password_hash text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    updated_at timestamp with time zone DEFAULT now() NOT NULL,
    role text DEFAULT 'user'::text NOT NULL,
    enabled boolean DEFAULT true NOT NULL,
    security_version bigint DEFAULT 0 NOT NULL,
    security_changed_at timestamp with time zone DEFAULT clock_timestamp() NOT NULL,
    totp_secret bytea,
    totp_last_step bigint DEFAULT '-1'::integer NOT NULL,
    webauthn_handle bytea DEFAULT decode(replace((gen_random_uuid())::text, '-'::text, ''::text), 'hex'::text) NOT NULL,
    removed_at timestamp with time zone,
    CONSTRAINT users_nickname_check CHECK ((char_length(nickname) <= 64)),
    CONSTRAINT users_removed_disabled_check CHECK (((removed_at IS NULL) OR (NOT enabled))),
    CONSTRAINT users_role_check CHECK ((role = ANY (ARRAY['admin'::text, 'user'::text])))
);

CREATE TABLE vnc_connection_grants (
    user_id bigint NOT NULL,
    host_id bigint NOT NULL,
    connection_id bigint NOT NULL
);

CREATE TABLE vnc_desktops (
    id bigint NOT NULL,
    host_id bigint NOT NULL,
    name text DEFAULT 'VNC'::text NOT NULL,
    address text NOT NULL,
    port integer NOT NULL,
    password_ciphertext bytea,
    ssh_gateway_id bigint,
    agent_gateway_host_id bigint,
    version uuid NOT NULL,
    CONSTRAINT vnc_desktops_gateway_check CHECK ((num_nonnulls(ssh_gateway_id, agent_gateway_host_id) <= 1)),
    CONSTRAINT vnc_desktops_port_check CHECK (((port >= 1) AND (port <= 65535)))
);

ALTER TABLE ONLY account_github
    ADD CONSTRAINT account_github_pkey PRIMARY KEY (github_id);

ALTER TABLE ONLY account_github
    ADD CONSTRAINT account_github_user_id_key UNIQUE (user_id);

ALTER TABLE ONLY account_passkeys
    ADD CONSTRAINT account_passkeys_pkey PRIMARY KEY (id);

ALTER TABLE ONLY agent_certificate_renewals
    ADD CONSTRAINT agent_certificate_renewals_pkey PRIMARY KEY (agent_id, previous_fingerprint, signing_ca_id);

ALTER TABLE ONLY agent_certificate_status
    ADD CONSTRAINT agent_certificate_status_pkey PRIMARY KEY (agent_id);

ALTER TABLE ONLY agent_disk_health_latest
    ADD CONSTRAINT agent_disk_health_latest_pkey PRIMARY KEY (agent_id);

ALTER TABLE ONLY agent_metric_latest
    ADD CONSTRAINT agent_metric_latest_pkey PRIMARY KEY (agent_id);

ALTER TABLE ONLY agent_smart_streams
    ADD CONSTRAINT agent_smart_streams_pkey PRIMARY KEY (agent_id);

ALTER TABLE ONLY agents
    ADD CONSTRAINT agents_credential_hash_key UNIQUE (credential_hash);

ALTER TABLE ONLY agents
    ADD CONSTRAINT agents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_context_checkpoints
    ADD CONSTRAINT ai_context_checkpoints_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_execution_notifications
    ADD CONSTRAINT ai_execution_notifications_pkey PRIMARY KEY (execution_id);

ALTER TABLE ONLY ai_models
    ADD CONSTRAINT ai_models_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_personal_access_requests
    ADD CONSTRAINT ai_personal_access_requests_pkey PRIMARY KEY (tool_id);

ALTER TABLE ONLY ai_personal_file_grants
    ADD CONSTRAINT ai_personal_file_grants_pkey PRIMARY KEY (conversation_id, path);

ALTER TABLE ONLY ai_personal_memory_snapshots
    ADD CONSTRAINT ai_personal_memory_snapshots_pkey PRIMARY KEY (conversation_id);

ALTER TABLE ONLY ai_tool_calls
    ADD CONSTRAINT ai_tool_calls_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_tool_calls
    ADD CONSTRAINT ai_tool_calls_turn_id_call_id_key UNIQUE (turn_id, call_id);

ALTER TABLE ONLY ai_turns
    ADD CONSTRAINT ai_turns_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_user_id_request_id_key UNIQUE (user_id, request_id);

ALTER TABLE ONLY alert_webhook_config
    ADD CONSTRAINT alert_webhook_config_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY alert_webhook_deliveries
    ADD CONSTRAINT alert_webhook_deliveries_pkey PRIMARY KEY (event_id);

ALTER TABLE ONLY asset_groups
    ADD CONSTRAINT asset_groups_pkey PRIMARY KEY (id);

ALTER TABLE ONLY audit_logs
    ADD CONSTRAINT audit_logs_pkey PRIMARY KEY (id);

ALTER TABLE ONLY auth_flows
    ADD CONSTRAINT auth_flows_pkey PRIMARY KEY (id);

ALTER TABLE ONLY auth_login_settings
    ADD CONSTRAINT auth_login_settings_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY auth_rate_limits
    ADD CONSTRAINT auth_rate_limits_pkey PRIMARY KEY (id);

ALTER TABLE ONLY certificate_authorities
    ADD CONSTRAINT certificate_authorities_pkey PRIMARY KEY (id);

ALTER TABLE ONLY certificate_authority_lifecycle
    ADD CONSTRAINT certificate_authority_lifecycle_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY credentials
    ADD CONSTRAINT credentials_pkey PRIMARY KEY (id);

ALTER TABLE ONLY database_connections
    ADD CONSTRAINT database_connections_pkey PRIMARY KEY (id);

ALTER TABLE ONLY database_credentials
    ADD CONSTRAINT database_credentials_pkey PRIMARY KEY (id);

ALTER TABLE ONLY database_executions
    ADD CONSTRAINT database_executions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY database_grants
    ADD CONSTRAINT database_grants_pkey PRIMARY KEY (connection_id, user_id);

ALTER TABLE ONLY database_query_workspaces
    ADD CONSTRAINT database_query_workspaces_pkey PRIMARY KEY (user_id, connection_id);

ALTER TABLE ONLY disk_health_samples
    ADD CONSTRAINT disk_health_samples_pkey PRIMARY KEY (id);

ALTER TABLE ONLY enrollment_tokens
    ADD CONSTRAINT enrollment_tokens_pkey PRIMARY KEY (id);

ALTER TABLE ONLY enrollment_tokens
    ADD CONSTRAINT enrollment_tokens_token_hash_key UNIQUE (token_hash);

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_pkey PRIMARY KEY (id);

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_tool_id_key UNIQUE (tool_id);

ALTER TABLE ONLY execution_reviews
    ADD CONSTRAINT execution_reviews_pkey PRIMARY KEY (operation_id);

ALTER TABLE ONLY execution_sessions
    ADD CONSTRAINT execution_sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_database_target_id_key UNIQUE (database_target_id);

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_ssh_target_id_key UNIQUE (ssh_target_id);

ALTER TABLE ONLY host_grants
    ADD CONSTRAINT host_grants_pkey PRIMARY KEY (user_id, host_id);

ALTER TABLE ONLY hosts
    ADD CONSTRAINT hosts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY jdbc_download_settings
    ADD CONSTRAINT jdbc_download_settings_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY memory_embedding_indexes
    ADD CONSTRAINT memory_embedding_indexes_pkey PRIMARY KEY (entry_id);

ALTER TABLE ONLY memory_embedding_rebuild_targets
    ADD CONSTRAINT memory_embedding_rebuild_targets_pkey PRIMARY KEY (entry_id);

ALTER TABLE ONLY memory_entries
    ADD CONSTRAINT memory_entries_pkey PRIMARY KEY (id);

ALTER TABLE ONLY memory_entry_hosts
    ADD CONSTRAINT memory_entry_hosts_pkey PRIMARY KEY (entry_id, host_id);

ALTER TABLE ONLY memory_entry_versions
    ADD CONSTRAINT memory_entry_versions_pkey PRIMARY KEY (entry_id, version);

ALTER TABLE ONLY memory_mutations
    ADD CONSTRAINT memory_mutations_pkey PRIMARY KEY (actor_id, request_key);

ALTER TABLE ONLY memory_readers
    ADD CONSTRAINT memory_readers_pkey PRIMARY KEY (entry_id, user_id);

ALTER TABLE ONLY monitor_alert_events
    ADD CONSTRAINT monitor_alert_events_pkey PRIMARY KEY (id);

ALTER TABLE ONLY monitor_alert_host_rules
    ADD CONSTRAINT monitor_alert_host_rules_pkey PRIMARY KEY (host_id, kind);

ALTER TABLE ONLY monitor_alert_incidents
    ADD CONSTRAINT monitor_alert_incidents_pkey PRIMARY KEY (id);

ALTER TABLE ONLY monitor_alert_maintenance
    ADD CONSTRAINT monitor_alert_maintenance_pkey PRIMARY KEY (host_id);

ALTER TABLE ONLY monitor_alert_rules
    ADD CONSTRAINT monitor_alert_rules_pkey PRIMARY KEY (kind);

ALTER TABLE ONLY monitor_alert_states
    ADD CONSTRAINT monitor_alert_states_pkey PRIMARY KEY (host_id, kind, device_id);

ALTER TABLE ONLY personal_space_mounts
    ADD CONSTRAINT personal_space_mounts_pkey PRIMARY KEY (id);

ALTER TABLE ONLY personal_spaces
    ADD CONSTRAINT personal_spaces_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY public_monitor_nodes
    ADD CONSTRAINT public_monitor_nodes_pkey PRIMARY KEY (host_id);

ALTER TABLE ONLY public_monitor_nodes
    ADD CONSTRAINT public_monitor_nodes_public_key_key UNIQUE (public_key);

ALTER TABLE ONLY public_monitor_settings
    ADD CONSTRAINT public_monitor_settings_pkey PRIMARY KEY (singleton);

ALTER TABLE ONLY public_monitor_wallpapers
    ADD CONSTRAINT public_monitor_wallpapers_media_id_key UNIQUE (media_id);

ALTER TABLE ONLY public_monitor_wallpapers
    ADD CONSTRAINT public_monitor_wallpapers_pkey PRIMARY KEY (slot);

ALTER TABLE ONLY rdp_connection_grants
    ADD CONSTRAINT rdp_connection_grants_pkey PRIMARY KEY (user_id, host_id, connection_id);

ALTER TABLE ONLY rdp_desktops
    ADD CONSTRAINT rdp_desktops_host_id_id_key UNIQUE (host_id, id);

ALTER TABLE ONLY rdp_desktops
    ADD CONSTRAINT rdp_desktops_pkey PRIMARY KEY (id);

ALTER TABLE ONLY sessions
    ADD CONSTRAINT sessions_pkey PRIMARY KEY (id);

ALTER TABLE ONLY ssh_connection_grants
    ADD CONSTRAINT ssh_connection_grants_pkey PRIMARY KEY (user_id, host_id, connection_id);

ALTER TABLE ONLY ssh_connections
    ADD CONSTRAINT ssh_connections_host_id_id_key UNIQUE (host_id, id);

ALTER TABLE ONLY ssh_connections
    ADD CONSTRAINT ssh_connections_pkey PRIMARY KEY (id);

ALTER TABLE ONLY system_settings
    ADD CONSTRAINT system_settings_pkey PRIMARY KEY (key);

ALTER TABLE ONLY user_ai_preferences
    ADD CONSTRAINT user_ai_preferences_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY user_appearance_media
    ADD CONSTRAINT user_appearance_media_id_key UNIQUE (id);

ALTER TABLE ONLY user_appearance_media
    ADD CONSTRAINT user_appearance_media_pkey PRIMARY KEY (user_id, slot);

ALTER TABLE ONLY user_appearance
    ADD CONSTRAINT user_appearance_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY user_asset_orders
    ADD CONSTRAINT user_asset_orders_pkey PRIMARY KEY (user_id, kind);

ALTER TABLE ONLY user_locale_preferences
    ADD CONSTRAINT user_locale_preferences_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY user_preferences
    ADD CONSTRAINT user_preferences_pkey PRIMARY KEY (user_id);

ALTER TABLE ONLY users
    ADD CONSTRAINT users_pkey PRIMARY KEY (id);

ALTER TABLE ONLY users
    ADD CONSTRAINT users_username_key UNIQUE (username);

ALTER TABLE ONLY vnc_connection_grants
    ADD CONSTRAINT vnc_connection_grants_pkey PRIMARY KEY (user_id, host_id, connection_id);

ALTER TABLE ONLY vnc_desktops
    ADD CONSTRAINT vnc_desktops_host_id_id_key UNIQUE (host_id, id);

ALTER TABLE ONLY vnc_desktops
    ADD CONSTRAINT vnc_desktops_pkey PRIMARY KEY (id);

CREATE INDEX ai_context_checkpoints_conversation ON ai_context_checkpoints USING btree (conversation_id, id DESC);

CREATE INDEX ai_conversations_active_owner ON ai_conversations USING btree (user_id, updated_at DESC) WHERE (NOT archived);

CREATE INDEX ai_conversations_owner ON ai_conversations USING btree (user_id, updated_at DESC);

CREATE INDEX ai_conversations_owner_archive ON ai_conversations USING btree (user_id, archived, updated_at DESC);

CREATE INDEX ai_execution_notifications_pending ON ai_execution_notifications USING btree (conversation_id, execution_id) WHERE (status = 'pending'::text);

CREATE UNIQUE INDEX ai_one_running_turn_per_user ON ai_turns USING btree (user_id) WHERE (status = 'running'::text);

CREATE INDEX ai_tool_calls_turn ON ai_tool_calls USING btree (turn_id, id);

CREATE INDEX ai_turns_conversation ON ai_turns USING btree (conversation_id, id);

CREATE INDEX ai_user_messages_applied ON ai_user_messages USING btree (applied_turn_id, id) WHERE (status = 'included'::text);

CREATE INDEX ai_user_messages_conversation ON ai_user_messages USING btree (conversation_id, id);

CREATE INDEX ai_user_messages_pending ON ai_user_messages USING btree (conversation_id, mode, id) WHERE (status = 'pending'::text);

CREATE INDEX alert_webhook_delivery_history ON alert_webhook_deliveries USING btree (created_at DESC, event_id DESC);

CREATE INDEX alert_webhook_delivery_pending ON alert_webhook_deliveries USING btree (next_attempt_at, event_id) WHERE (status = ANY (ARRAY['pending'::text, 'sending'::text]));

CREATE INDEX disk_health_samples_history ON disk_health_samples USING btree (host_id, device_id, received_at DESC, id DESC);

CREATE UNIQUE INDEX disk_health_samples_legacy_observation ON disk_health_samples USING btree (agent_id, device_id, policy_revision, family, observed_at) WHERE (sample_sequence IS NULL);

CREATE INDEX disk_health_samples_retention ON disk_health_samples USING btree (received_at);

CREATE UNIQUE INDEX disk_health_samples_sequenced_observation ON disk_health_samples USING btree (agent_id, device_id, stream_generation, sample_sequence, family) WHERE (sample_sequence IS NOT NULL);

CREATE INDEX disk_health_samples_source ON disk_health_samples USING btree (agent_id, device_id, policy_revision, family, observed_at);

CREATE UNIQUE INDEX execution_file_undo_request ON execution_operations USING btree (user_id, conversation_id, undo_request_id) WHERE (undo_request_id IS NOT NULL);

CREATE UNIQUE INDEX execution_file_undo_source ON execution_operations USING btree (undo_of_operation_id) WHERE ((undo_of_operation_id IS NOT NULL) AND (status = ANY (ARRAY['prepared'::text, 'running'::text, 'unknown'::text, 'completed'::text])));

CREATE INDEX execution_operations_conversation ON execution_operations USING btree (conversation_id, id);

CREATE INDEX execution_sessions_owner ON execution_sessions USING btree (user_id, conversation_id);

CREATE INDEX idx_account_passkeys_user ON account_passkeys USING btree (user_id);

CREATE INDEX idx_agents_host ON agents USING btree (host_id);

CREATE UNIQUE INDEX idx_asset_groups_sibling_name ON asset_groups USING btree (COALESCE(parent_id, (0)::bigint), name);

CREATE INDEX idx_audit_logs_actor_time ON audit_logs USING btree (actor, created_at DESC);

CREATE INDEX idx_audit_logs_time ON audit_logs USING btree (created_at DESC, id DESC);

CREATE INDEX idx_auth_flows_expiry ON auth_flows USING btree (expires_at);

CREATE INDEX idx_auth_flows_user ON auth_flows USING btree (user_id);

CREATE INDEX idx_database_execution_actor ON database_executions USING btree (user_id, created_at DESC);

CREATE INDEX idx_database_execution_history ON database_executions USING btree (user_id, connection_id, COALESCE(dispatched_at, created_at) DESC, id DESC) WHERE (status <> 'prepared'::text);

CREATE INDEX idx_enrollment_tokens_host ON enrollment_tokens USING btree (host_id);

CREATE INDEX idx_gateway_paths_agent ON gateway_paths USING btree (agent_gateway_host_id);

CREATE INDEX idx_gateway_paths_ssh ON gateway_paths USING btree (ssh_gateway_id);

CREATE INDEX idx_host_grants_host ON host_grants USING btree (host_id);

CREATE UNIQUE INDEX idx_hosts_active_name ON hosts USING btree (name) WHERE (removed_at IS NULL);

CREATE INDEX idx_hosts_group ON hosts USING btree (group_id);

CREATE INDEX idx_rdp_connection_grants_connection ON rdp_connection_grants USING btree (host_id, connection_id);

CREATE INDEX idx_rdp_desktops_agent ON rdp_desktops USING btree (agent_gateway_host_id);

CREATE INDEX idx_rdp_desktops_ssh ON rdp_desktops USING btree (ssh_gateway_id);

CREATE INDEX idx_sessions_user ON sessions USING btree (user_id);

CREATE INDEX idx_ssh_connection_grants_connection ON ssh_connection_grants USING btree (host_id, connection_id);

CREATE INDEX idx_ssh_connections_credential ON ssh_connections USING btree (credential_id);

CREATE INDEX idx_ssh_connections_host ON ssh_connections USING btree (host_id);

CREATE UNIQUE INDEX idx_users_webauthn_handle ON users USING btree (webauthn_handle);

CREATE INDEX idx_vnc_connection_grants_connection ON vnc_connection_grants USING btree (host_id, connection_id);

CREATE INDEX idx_vnc_desktops_agent ON vnc_desktops USING btree (agent_gateway_host_id);

CREATE INDEX idx_vnc_desktops_ssh ON vnc_desktops USING btree (ssh_gateway_id);

CREATE INDEX memory_entries_kind ON memory_entries USING btree (kind, deleted_at, updated_at DESC, id DESC);

CREATE INDEX memory_entries_machine ON memory_entries USING btree (host_id, deleted_at, updated_at DESC, id DESC) WHERE (kind = 'machine'::text);

CREATE INDEX memory_entries_personal ON memory_entries USING btree (owner_id, deleted_at, updated_at DESC, id DESC) WHERE (kind = 'personal'::text);

CREATE INDEX memory_entry_versions_turn ON memory_entry_versions USING btree (conversation_id, turn_id, actor_id, entry_id, version) WHERE (source_kind = 'ai'::text);

CREATE INDEX memory_readers_user ON memory_readers USING btree (user_id, entry_id);

CREATE UNIQUE INDEX monitor_alert_events_ended ON monitor_alert_events USING btree (incident_id) WHERE (phase <> 'firing'::text);

CREATE INDEX monitor_alert_events_host ON monitor_alert_events USING btree (host_id, id DESC);

CREATE UNIQUE INDEX monitor_alert_events_initial_phase ON monitor_alert_events USING btree (incident_id, phase) WHERE (maintenance_version IS NULL);

CREATE UNIQUE INDEX monitor_alert_events_resumption ON monitor_alert_events USING btree (incident_id, maintenance_version) WHERE (maintenance_version IS NOT NULL);

CREATE UNIQUE INDEX monitor_alert_incidents_active ON monitor_alert_incidents USING btree (host_id, kind, device_id) WHERE (state = 'active'::text);

CREATE INDEX monitor_alert_incidents_host ON monitor_alert_incidents USING btree (host_id, id DESC);

CREATE INDEX personal_space_mount_cleanup ON personal_space_mounts USING btree (node_id, state, expires_at);

CREATE TRIGGER users_authentication_changed BEFORE UPDATE ON users FOR EACH ROW EXECUTE FUNCTION invalidate_account_authentication();

ALTER TABLE ONLY account_github
    ADD CONSTRAINT account_github_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY account_passkeys
    ADD CONSTRAINT account_passkeys_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY agent_certificate_renewals
    ADD CONSTRAINT agent_certificate_renewals_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;

ALTER TABLE ONLY agent_certificate_renewals
    ADD CONSTRAINT agent_certificate_renewals_signing_ca_id_fkey FOREIGN KEY (signing_ca_id) REFERENCES certificate_authorities(id);

ALTER TABLE ONLY agent_certificate_status
    ADD CONSTRAINT agent_certificate_status_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;

ALTER TABLE ONLY agent_certificate_status
    ADD CONSTRAINT agent_certificate_status_certificate_ca_id_fkey FOREIGN KEY (certificate_ca_id) REFERENCES certificate_authorities(id);

ALTER TABLE ONLY agent_disk_health_latest
    ADD CONSTRAINT agent_disk_health_latest_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;

ALTER TABLE ONLY agent_metric_latest
    ADD CONSTRAINT agent_metric_latest_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id);

ALTER TABLE ONLY agent_smart_streams
    ADD CONSTRAINT agent_smart_streams_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;

ALTER TABLE ONLY agents
    ADD CONSTRAINT agents_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY ai_context_checkpoints
    ADD CONSTRAINT ai_context_checkpoints_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_context_checkpoints
    ADD CONSTRAINT ai_context_checkpoints_model_id_fkey FOREIGN KEY (model_id) REFERENCES ai_models(id);

ALTER TABLE ONLY ai_context_checkpoints
    ADD CONSTRAINT ai_context_checkpoints_through_turn_id_fkey FOREIGN KEY (through_turn_id) REFERENCES ai_turns(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_model_id_fkey FOREIGN KEY (model_id) REFERENCES ai_models(id);

ALTER TABLE ONLY ai_conversations
    ADD CONSTRAINT ai_conversations_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY ai_execution_notifications
    ADD CONSTRAINT ai_execution_notifications_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_execution_notifications
    ADD CONSTRAINT ai_execution_notifications_execution_id_fkey FOREIGN KEY (execution_id) REFERENCES execution_operations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_execution_notifications
    ADD CONSTRAINT ai_execution_notifications_turn_id_fkey FOREIGN KEY (turn_id) REFERENCES ai_turns(id) ON DELETE SET NULL;

ALTER TABLE ONLY ai_execution_notifications
    ADD CONSTRAINT ai_execution_notifications_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY ai_personal_access_requests
    ADD CONSTRAINT ai_personal_access_requests_tool_id_fkey FOREIGN KEY (tool_id) REFERENCES ai_tool_calls(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_personal_file_grants
    ADD CONSTRAINT ai_personal_file_grants_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_personal_memory_snapshots
    ADD CONSTRAINT ai_personal_memory_snapshots_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_tool_calls
    ADD CONSTRAINT ai_tool_calls_turn_id_fkey FOREIGN KEY (turn_id) REFERENCES ai_turns(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_turns
    ADD CONSTRAINT ai_turns_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_turns
    ADD CONSTRAINT ai_turns_model_id_fkey FOREIGN KEY (model_id) REFERENCES ai_models(id);

ALTER TABLE ONLY ai_turns
    ADD CONSTRAINT ai_turns_trigger_execution_id_fkey FOREIGN KEY (trigger_execution_id) REFERENCES execution_operations(id) ON DELETE SET NULL;

ALTER TABLE ONLY ai_turns
    ADD CONSTRAINT ai_turns_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_applied_turn_id_fkey FOREIGN KEY (applied_turn_id) REFERENCES ai_turns(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_target_turn_id_fkey FOREIGN KEY (target_turn_id) REFERENCES ai_turns(id) ON DELETE CASCADE;

ALTER TABLE ONLY ai_user_messages
    ADD CONSTRAINT ai_user_messages_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY alert_webhook_config
    ADD CONSTRAINT alert_webhook_config_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE ONLY alert_webhook_deliveries
    ADD CONSTRAINT alert_webhook_deliveries_event_id_fkey FOREIGN KEY (event_id) REFERENCES monitor_alert_events(id) ON DELETE RESTRICT;

ALTER TABLE ONLY asset_groups
    ADD CONSTRAINT asset_groups_parent_id_fkey FOREIGN KEY (parent_id) REFERENCES asset_groups(id);

ALTER TABLE ONLY auth_flows
    ADD CONSTRAINT auth_flows_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY certificate_authority_lifecycle
    ADD CONSTRAINT certificate_authority_lifecycle_active_ca_id_fkey FOREIGN KEY (active_ca_id) REFERENCES certificate_authorities(id);

ALTER TABLE ONLY certificate_authority_lifecycle
    ADD CONSTRAINT certificate_authority_lifecycle_next_ca_id_fkey FOREIGN KEY (next_ca_id) REFERENCES certificate_authorities(id);

ALTER TABLE ONLY certificate_authority_lifecycle
    ADD CONSTRAINT certificate_authority_lifecycle_previous_ca_id_fkey FOREIGN KEY (previous_ca_id) REFERENCES certificate_authorities(id);

ALTER TABLE ONLY database_connections
    ADD CONSTRAINT database_connections_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES database_credentials(id);

ALTER TABLE ONLY database_executions
    ADD CONSTRAINT database_executions_connection_id_fkey FOREIGN KEY (connection_id) REFERENCES database_connections(id);

ALTER TABLE ONLY database_executions
    ADD CONSTRAINT database_executions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY database_grants
    ADD CONSTRAINT database_grants_connection_id_fkey FOREIGN KEY (connection_id) REFERENCES database_connections(id) ON DELETE CASCADE;

ALTER TABLE ONLY database_grants
    ADD CONSTRAINT database_grants_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY database_query_workspaces
    ADD CONSTRAINT database_query_workspaces_connection_id_fkey FOREIGN KEY (connection_id) REFERENCES database_connections(id) ON DELETE CASCADE;

ALTER TABLE ONLY database_query_workspaces
    ADD CONSTRAINT database_query_workspaces_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY disk_health_samples
    ADD CONSTRAINT disk_health_samples_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id);

ALTER TABLE ONLY disk_health_samples
    ADD CONSTRAINT disk_health_samples_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY enrollment_tokens
    ADD CONSTRAINT enrollment_tokens_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE SET NULL;

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_execution_session_id_fkey FOREIGN KEY (execution_session_id) REFERENCES execution_sessions(id);

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_tool_id_fkey FOREIGN KEY (tool_id) REFERENCES ai_tool_calls(id) ON DELETE SET NULL;

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_undo_of_operation_id_fkey FOREIGN KEY (undo_of_operation_id) REFERENCES execution_operations(id);

ALTER TABLE ONLY execution_operations
    ADD CONSTRAINT execution_operations_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY execution_reviews
    ADD CONSTRAINT execution_reviews_model_id_fkey FOREIGN KEY (model_id) REFERENCES ai_models(id);

ALTER TABLE ONLY execution_reviews
    ADD CONSTRAINT execution_reviews_operation_id_fkey FOREIGN KEY (operation_id) REFERENCES execution_operations(id) ON DELETE CASCADE;

ALTER TABLE ONLY execution_sessions
    ADD CONSTRAINT execution_sessions_conversation_id_fkey FOREIGN KEY (conversation_id) REFERENCES ai_conversations(id) ON DELETE SET NULL;

ALTER TABLE ONLY execution_sessions
    ADD CONSTRAINT execution_sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id);

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_agent_gateway_host_id_fkey FOREIGN KEY (agent_gateway_host_id) REFERENCES hosts(id) ON DELETE RESTRICT;

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_database_target_id_fkey FOREIGN KEY (database_target_id) REFERENCES database_connections(id) ON DELETE CASCADE;

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_ssh_gateway_id_fkey FOREIGN KEY (ssh_gateway_id) REFERENCES ssh_connections(id) ON DELETE RESTRICT;

ALTER TABLE ONLY gateway_paths
    ADD CONSTRAINT gateway_paths_ssh_target_id_fkey FOREIGN KEY (ssh_target_id) REFERENCES ssh_connections(id) ON DELETE CASCADE;

ALTER TABLE ONLY host_grants
    ADD CONSTRAINT host_grants_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY host_grants
    ADD CONSTRAINT host_grants_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY hosts
    ADD CONSTRAINT hosts_group_id_fkey FOREIGN KEY (group_id) REFERENCES asset_groups(id);

ALTER TABLE ONLY jdbc_download_settings
    ADD CONSTRAINT jdbc_download_settings_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES users(id);

ALTER TABLE ONLY memory_embedding_indexes
    ADD CONSTRAINT memory_embedding_indexes_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_embedding_rebuild_targets
    ADD CONSTRAINT memory_embedding_rebuild_targets_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_entries
    ADD CONSTRAINT memory_entries_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_entries
    ADD CONSTRAINT memory_entries_owner_id_fkey FOREIGN KEY (owner_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_entry_hosts
    ADD CONSTRAINT memory_entry_hosts_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_entry_hosts
    ADD CONSTRAINT memory_entry_hosts_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_entry_versions
    ADD CONSTRAINT memory_entry_versions_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE ONLY memory_entry_versions
    ADD CONSTRAINT memory_entry_versions_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_mutations
    ADD CONSTRAINT memory_mutations_actor_id_fkey FOREIGN KEY (actor_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_mutations
    ADD CONSTRAINT memory_mutations_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_readers
    ADD CONSTRAINT memory_readers_entry_id_fkey FOREIGN KEY (entry_id) REFERENCES memory_entries(id) ON DELETE CASCADE;

ALTER TABLE ONLY memory_readers
    ADD CONSTRAINT memory_readers_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY monitor_alert_events
    ADD CONSTRAINT monitor_alert_events_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY monitor_alert_events
    ADD CONSTRAINT monitor_alert_events_incident_id_fkey FOREIGN KEY (incident_id) REFERENCES monitor_alert_incidents(id);

ALTER TABLE ONLY monitor_alert_events
    ADD CONSTRAINT monitor_alert_events_kind_fkey FOREIGN KEY (kind) REFERENCES monitor_alert_rules(kind);

ALTER TABLE ONLY monitor_alert_host_rules
    ADD CONSTRAINT monitor_alert_host_rules_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY monitor_alert_host_rules
    ADD CONSTRAINT monitor_alert_host_rules_kind_fkey FOREIGN KEY (kind) REFERENCES monitor_alert_rules(kind);

ALTER TABLE ONLY monitor_alert_host_rules
    ADD CONSTRAINT monitor_alert_host_rules_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE ONLY monitor_alert_incidents
    ADD CONSTRAINT monitor_alert_incidents_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY monitor_alert_incidents
    ADD CONSTRAINT monitor_alert_incidents_kind_fkey FOREIGN KEY (kind) REFERENCES monitor_alert_rules(kind);

ALTER TABLE ONLY monitor_alert_maintenance
    ADD CONSTRAINT monitor_alert_maintenance_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY monitor_alert_maintenance
    ADD CONSTRAINT monitor_alert_maintenance_started_by_fkey FOREIGN KEY (started_by) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE ONLY monitor_alert_rules
    ADD CONSTRAINT monitor_alert_rules_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES users(id) ON DELETE SET NULL;

ALTER TABLE ONLY monitor_alert_states
    ADD CONSTRAINT monitor_alert_states_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY monitor_alert_states
    ADD CONSTRAINT monitor_alert_states_incident_id_fkey FOREIGN KEY (incident_id) REFERENCES monitor_alert_incidents(id);

ALTER TABLE ONLY monitor_alert_states
    ADD CONSTRAINT monitor_alert_states_kind_fkey FOREIGN KEY (kind) REFERENCES monitor_alert_rules(kind);

ALTER TABLE ONLY personal_space_mounts
    ADD CONSTRAINT personal_space_mounts_agent_id_fkey FOREIGN KEY (agent_id) REFERENCES agents(id) ON DELETE CASCADE;

ALTER TABLE ONLY personal_space_mounts
    ADD CONSTRAINT personal_space_mounts_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY personal_space_mounts
    ADD CONSTRAINT personal_space_mounts_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY personal_spaces
    ADD CONSTRAINT personal_spaces_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY public_monitor_nodes
    ADD CONSTRAINT public_monitor_nodes_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY rdp_connection_grants
    ADD CONSTRAINT rdp_connection_grants_host_id_connection_id_fkey FOREIGN KEY (host_id, connection_id) REFERENCES rdp_desktops(host_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY rdp_connection_grants
    ADD CONSTRAINT rdp_connection_grants_user_id_host_id_fkey FOREIGN KEY (user_id, host_id) REFERENCES host_grants(user_id, host_id) ON DELETE CASCADE;

ALTER TABLE ONLY rdp_desktops
    ADD CONSTRAINT rdp_desktops_agent_gateway_host_id_fkey FOREIGN KEY (agent_gateway_host_id) REFERENCES hosts(id) ON DELETE RESTRICT;

ALTER TABLE ONLY rdp_desktops
    ADD CONSTRAINT rdp_desktops_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY rdp_desktops
    ADD CONSTRAINT rdp_desktops_ssh_gateway_id_fkey FOREIGN KEY (ssh_gateway_id) REFERENCES ssh_connections(id) ON DELETE RESTRICT;

ALTER TABLE ONLY sessions
    ADD CONSTRAINT sessions_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY ssh_connection_grants
    ADD CONSTRAINT ssh_connection_grants_host_id_connection_id_fkey FOREIGN KEY (host_id, connection_id) REFERENCES ssh_connections(host_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY ssh_connection_grants
    ADD CONSTRAINT ssh_connection_grants_user_id_host_id_fkey FOREIGN KEY (user_id, host_id) REFERENCES host_grants(user_id, host_id) ON DELETE CASCADE;

ALTER TABLE ONLY ssh_connections
    ADD CONSTRAINT ssh_connections_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES credentials(id);

ALTER TABLE ONLY ssh_connections
    ADD CONSTRAINT ssh_connections_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id);

ALTER TABLE ONLY system_settings
    ADD CONSTRAINT system_settings_updated_by_fkey FOREIGN KEY (updated_by) REFERENCES users(id);

ALTER TABLE ONLY user_ai_preferences
    ADD CONSTRAINT user_ai_preferences_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY user_appearance_media
    ADD CONSTRAINT user_appearance_media_user_id_fkey FOREIGN KEY (user_id) REFERENCES user_appearance(user_id) ON DELETE CASCADE;

ALTER TABLE ONLY user_appearance
    ADD CONSTRAINT user_appearance_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY user_asset_orders
    ADD CONSTRAINT user_asset_orders_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY user_locale_preferences
    ADD CONSTRAINT user_locale_preferences_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY user_preferences
    ADD CONSTRAINT user_preferences_user_id_fkey FOREIGN KEY (user_id) REFERENCES users(id) ON DELETE CASCADE;

ALTER TABLE ONLY vnc_connection_grants
    ADD CONSTRAINT vnc_connection_grants_host_id_connection_id_fkey FOREIGN KEY (host_id, connection_id) REFERENCES vnc_desktops(host_id, id) ON DELETE CASCADE;

ALTER TABLE ONLY vnc_connection_grants
    ADD CONSTRAINT vnc_connection_grants_user_id_host_id_fkey FOREIGN KEY (user_id, host_id) REFERENCES host_grants(user_id, host_id) ON DELETE CASCADE;

ALTER TABLE ONLY vnc_desktops
    ADD CONSTRAINT vnc_desktops_agent_gateway_host_id_fkey FOREIGN KEY (agent_gateway_host_id) REFERENCES hosts(id) ON DELETE RESTRICT;

ALTER TABLE ONLY vnc_desktops
    ADD CONSTRAINT vnc_desktops_host_id_fkey FOREIGN KEY (host_id) REFERENCES hosts(id) ON DELETE CASCADE;

ALTER TABLE ONLY vnc_desktops
    ADD CONSTRAINT vnc_desktops_ssh_gateway_id_fkey FOREIGN KEY (ssh_gateway_id) REFERENCES ssh_connections(id) ON DELETE RESTRICT;

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('agent_data_timeout', 1, false, 60, 15, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('cpu', 1, false, 90, 80, 60, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('memory', 1, false, 90, 80, 60, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('root_disk', 1, false, 90, 80, 60, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_health', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_temperature', 1, false, 60, 55, 120, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_media_errors', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_reallocated', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_pending_sectors', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_uncorrectable', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_crc', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_life', 1, false, 20, 25, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_spare', 1, false, 10, 15, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO monitor_alert_rules (kind, version, enabled, threshold, recovery_threshold, hold_seconds, updated_by, updated_at) VALUES ('smart_self_test', 1, false, 1, 0, 0, NULL, '1970-01-01 00:00:00+00');

INSERT INTO certificate_authority_lifecycle (singleton, revision, phase, active_ca_id, next_ca_id, previous_ca_id) VALUES (true, 1, 'stable', NULL, NULL, NULL);

INSERT INTO public_monitor_settings (singleton, enabled, version) VALUES (true, false, 0);

-- The full HostDetails snapshot remains in agent_metric_latest.
CREATE TABLE agent_metric_samples (
    id bigint PRIMARY KEY,
    agent_id text NOT NULL REFERENCES agents(id),
    sampled_at timestamptz NOT NULL,
    cpu_usage double precision NOT NULL,
    memory_usage double precision NOT NULL,
    disk_usage double precision NOT NULL,
    disk_mount double precision,
    swap double precision,
    load1 double precision,
    load5 double precision,
    load15 double precision,
    connections bigint,
    processes bigint,
    net_uplink_send double precision,
    net_uplink_recv double precision,
    partial_send double precision,
    partial_recv double precision,
    net_send double precision,
    net_recv double precision,
    net_sent_bytes numeric(20,0),
    net_received_bytes numeric(20,0),
    net_interval_start timestamptz,
    tcp_connections bigint,
    udp_connections bigint
);
CREATE INDEX idx_agent_metric_samples_agent_time ON agent_metric_samples (agent_id, sampled_at DESC);
CREATE INDEX idx_agent_metric_samples_time ON agent_metric_samples (sampled_at);

-- A metric can be absent even in an existing archive bucket. Preserve NULLs,
-- including for old buckets without a mount percentage or memory statistic.
CREATE TABLE agent_metric_rollups (
    agent_id text NOT NULL REFERENCES agents(id),
    bucket_at timestamptz NOT NULL,
    resolution integer NOT NULL CHECK (resolution IN (60, 300)),
    cpu_sum double precision,
    cpu_min double precision,
    cpu_max double precision,
    memory_sum double precision,
    memory_min double precision,
    memory_max double precision,
    disk_sum double precision,
    disk_min double precision,
    disk_max double precision,
    disk_mount_sum double precision,
    disk_mount_min double precision,
    disk_mount_max double precision,
    swap_sum double precision,
    swap_min double precision,
    swap_max double precision,
    load1_sum double precision,
    load1_min double precision,
    load1_max double precision,
    load5_sum double precision,
    load5_min double precision,
    load5_max double precision,
    load15_sum double precision,
    load15_min double precision,
    load15_max double precision,
    connections_sum double precision,
    connections_min double precision,
    connections_max double precision,
    processes_sum double precision,
    processes_min double precision,
    processes_max double precision,
    net_uplink_send_sum double precision,
    net_uplink_send_min double precision,
    net_uplink_send_max double precision,
    net_uplink_recv_sum double precision,
    net_uplink_recv_min double precision,
    net_uplink_recv_max double precision,
    partial_send_sum double precision,
    partial_send_min double precision,
    partial_send_max double precision,
    partial_recv_sum double precision,
    partial_recv_min double precision,
    partial_recv_max double precision,
    net_send_sum double precision,
    net_send_min double precision,
    net_send_max double precision,
    net_recv_sum double precision,
    net_recv_min double precision,
    net_recv_max double precision,
    cpu_count integer,
    memory_count integer,
    disk_count integer,
    disk_mount_count integer,
    swap_count integer,
    load1_count integer,
    load5_count integer,
    load15_count integer,
    connections_count integer,
    processes_count integer,
    net_uplink_send_count integer,
    net_uplink_recv_count integer,
    partial_send_count integer,
    partial_recv_count integer,
    net_send_count integer,
    net_recv_count integer,
    net_sent_bytes numeric,
    net_received_bytes numeric,
    net_observation_count bigint,
    net_interval_start timestamptz,
    tcp_connections_sum double precision,
    tcp_connections_count integer,
    tcp_connections_min double precision,
    tcp_connections_max double precision,
    udp_connections_sum double precision,
    udp_connections_count integer,
    udp_connections_min double precision,
    udp_connections_max double precision,
    PRIMARY KEY (agent_id, bucket_at, resolution)
);
CREATE INDEX idx_agent_metric_rollups_time ON agent_metric_rollups (bucket_at);

CREATE TABLE ai_private_inputs (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    session_hash text NOT NULL REFERENCES sessions(id) ON DELETE CASCADE,
    conversation_id bigint NOT NULL REFERENCES ai_conversations(id) ON DELETE CASCADE,
    agent_id text NOT NULL REFERENCES agents(id) ON DELETE CASCADE,
    host_id bigint NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    tool_id bigint UNIQUE REFERENCES ai_tool_calls(id) ON DELETE CASCADE,
    purpose text NOT NULL,
    kind text NOT NULL CHECK (kind IN ('account', 'token')),
    encrypted_input bytea,
    expires_at timestamptz NOT NULL,
    CHECK (tool_id IS NOT NULL OR encrypted_input IS NOT NULL)
);
CREATE INDEX idx_ai_private_inputs_conversation ON ai_private_inputs (conversation_id, user_id);
CREATE INDEX idx_ai_private_inputs_expiry ON ai_private_inputs (expires_at);

ALTER TABLE hosts ADD COLUMN agent_auto_update boolean NOT NULL DEFAULT true;

CREATE TABLE agent_update_tasks (
    id uuid PRIMARY KEY,
    host_id bigint NOT NULL REFERENCES hosts(id),
    agent_id text NOT NULL REFERENCES agents(id),
    requested_by bigint,
    from_version text NOT NULL,
    to_version text NOT NULL,
    source_commit text NOT NULL,
    source_sha256 text NOT NULL,
    install_method text NOT NULL,
    commit_permitted boolean NOT NULL DEFAULT false,
    target_commit text NOT NULL,
    arch text NOT NULL,
    sha256 text NOT NULL,
    binary_sha256 text NOT NULL,
    size_bytes bigint NOT NULL CHECK (size_bytes > 0),
    binary_size bigint NOT NULL CHECK (binary_size > 0),
    status text NOT NULL CHECK (status IN ('queued','waiting_idle','downloading','applying','committing','reconciling','succeeded','rolled_back','failed','cancelled')),
    reason text NOT NULL DEFAULT '',
    instance text NOT NULL DEFAULT '',
    attempt text NOT NULL DEFAULT '',
    retries integer NOT NULL DEFAULT 0,
    received bigint NOT NULL DEFAULT 0,
    created_at timestamptz NOT NULL DEFAULT now(),
    due_at timestamptz NOT NULL,
    updated_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz,
    CHECK ((finished_at IS NOT NULL) = (status IN ('succeeded','rolled_back','failed','cancelled')))
);
CREATE UNIQUE INDEX agent_update_active ON agent_update_tasks(agent_id) WHERE finished_at IS NULL;
CREATE INDEX agent_update_history ON agent_update_tasks(agent_id, created_at DESC);
CREATE INDEX agent_update_target ON agent_update_tasks(sha256, finished_at DESC);

-- MCP access is opt-in. A grant authenticates an OAuth client, never a
-- browser session. Password changes and account disablement invalidate it.
CREATE TABLE mcp_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version bigint NOT NULL DEFAULT 1 CHECK (version > 0),
    enabled boolean NOT NULL DEFAULT false,
    origin text NOT NULL DEFAULT '',
    CHECK (NOT enabled OR origin <> '')
);
INSERT INTO mcp_settings DEFAULT VALUES;

CREATE TABLE mcp_oauth_clients (
    client_id text PRIMARY KEY,
    client_name text NOT NULL,
    redirect_uris jsonb NOT NULL CHECK (jsonb_typeof(redirect_uris) = 'array'),
    expires_at timestamptz NOT NULL
);
CREATE INDEX idx_mcp_oauth_clients_expiry ON mcp_oauth_clients(expires_at);

-- Short-lived request handles are bound to the login that viewed consent.
CREATE TABLE mcp_oauth_requests (
    request_hash text PRIMARY KEY,
    session_hash text,
    client_id text NOT NULL,
    client_name text NOT NULL,
    redirect_uri text NOT NULL,
    challenge text NOT NULL,
    state text NOT NULL,
    scopes text NOT NULL,
    expires_at timestamptz NOT NULL
);
CREATE INDEX idx_mcp_oauth_requests_expiry ON mcp_oauth_requests(expires_at);

CREATE TABLE mcp_grants (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    security_version bigint NOT NULL,
    client_id text NOT NULL,
    client_name text NOT NULL,
    scopes text NOT NULL CHECK (scopes <> ''),
    all_resources boolean NOT NULL,
    host_ids jsonb NOT NULL CHECK (jsonb_typeof(host_ids) = 'array'),
    database_ids jsonb NOT NULL CHECK (jsonb_typeof(database_ids) = 'array'),
    created_at timestamptz NOT NULL DEFAULT now(),
    expires_at timestamptz NOT NULL,
    issued_at timestamptz,
    last_used_at timestamptz,
    revoked_at timestamptz,
    note text NOT NULL DEFAULT '' CHECK (char_length(note) <= 64),
    CHECK (NOT all_resources OR (host_ids = '[]' AND database_ids = '[]'))
);
CREATE INDEX idx_mcp_grants_owner ON mcp_grants(user_id, created_at DESC) WHERE revoked_at IS NULL;

-- Retain only hashes. Spent refresh tokens identify their grant on reuse.
CREATE TABLE mcp_oauth_tokens (
    token_hash text PRIMARY KEY,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('code','access','refresh')),
    redirect_uri text,
    challenge text,
    expires_at timestamptz NOT NULL,
    spent_at timestamptz,
    CHECK ((kind = 'code') = (redirect_uri IS NOT NULL AND challenge IS NOT NULL))
);
CREATE UNIQUE INDEX idx_mcp_oauth_current ON mcp_oauth_tokens(grant_id, kind) WHERE spent_at IS NULL;
CREATE INDEX idx_mcp_oauth_tokens_expiry ON mcp_oauth_tokens(expires_at);
CREATE INDEX idx_mcp_oauth_tokens_grant ON mcp_oauth_tokens(grant_id);

-- A transport can reconnect or multiplex work. A client must present an
-- opaque handle owned by the same grant to continue a particular task.
CREATE TABLE mcp_workspaces (
    id bigint PRIMARY KEY,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    work_hash text NOT NULL UNIQUE,
    created_at timestamptz NOT NULL DEFAULT now(),
    touched_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX idx_mcp_workspaces_grant ON mcp_workspaces(grant_id, touched_at);

-- Never store arguments, bearer tokens or raw tool results in this ledger.
CREATE TABLE mcp_tool_calls (
    id bigint PRIMARY KEY,
    work_id bigint NOT NULL REFERENCES mcp_workspaces(id) ON DELETE CASCADE,
    tool text NOT NULL,
    status text NOT NULL CHECK (status IN ('requested', 'succeeded', 'denied', 'failed', 'unknown')),
    resource_refs jsonb NOT NULL DEFAULT '[]'::jsonb CHECK (jsonb_typeof(resource_refs) = 'array'),
    started_at timestamptz NOT NULL DEFAULT now(),
    finished_at timestamptz
);
CREATE INDEX idx_mcp_tool_calls_work ON mcp_tool_calls(work_id, id DESC);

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

-- Access numbers are display addresses, not authorization or resource IDs.
ALTER TABLE hosts ADD COLUMN access_number bigint;
CREATE SEQUENCE host_access_number_seq OWNED BY hosts.access_number;
ALTER TABLE hosts ALTER COLUMN access_number SET DEFAULT nextval('host_access_number_seq');

-- Connection creation already holds a shared host lock for auditing.
-- Serialize allocation on a separate row to avoid lock upgrades.
CREATE TABLE ssh_access_counters (
    host_id bigint PRIMARY KEY REFERENCES hosts(id) ON DELETE CASCADE,
    next_connection_number bigint NOT NULL DEFAULT 1 CHECK (next_connection_number > 0)
);

-- A null connection identifies the host's Agent slot. Its enrolled identity
-- can change. A deleted SSH connection leaves the host counter untouched.
CREATE TABLE ssh_access_routes (
    host_id bigint NOT NULL REFERENCES hosts(id) ON DELETE CASCADE,
    connection_number bigint NOT NULL CHECK (connection_number > 0),
    ssh_connection_id bigint,
    PRIMARY KEY (host_id, connection_number),
    UNIQUE (ssh_connection_id),
    FOREIGN KEY (host_id, ssh_connection_id) REFERENCES ssh_connections(host_id, id) ON DELETE CASCADE
);
CREATE UNIQUE INDEX ssh_access_agent_slot ON ssh_access_routes(host_id) WHERE ssh_connection_id IS NULL;

ALTER TABLE hosts ALTER COLUMN access_number SET NOT NULL,
    ADD UNIQUE (access_number), ADD CHECK (access_number > 0);

-- Cover all enrollment, import and credential-management insertion paths.
CREATE FUNCTION allocate_ssh_access_route() RETURNS trigger
    LANGUAGE plpgsql SET search_path FROM CURRENT AS $$
DECLARE
    n bigint;
    ssh_id bigint;
BEGIN
    INSERT INTO ssh_access_counters(host_id) VALUES (NEW.host_id) ON CONFLICT DO NOTHING;
    SELECT next_connection_number INTO STRICT n FROM ssh_access_counters
    WHERE host_id = NEW.host_id FOR UPDATE;
    IF TG_TABLE_NAME = 'agents' THEN
        IF EXISTS (SELECT FROM ssh_access_routes WHERE host_id = NEW.host_id AND ssh_connection_id IS NULL) THEN
            RETURN NEW;
        END IF;
    ELSE
        ssh_id := NEW.id;
    END IF;
    UPDATE ssh_access_counters SET next_connection_number = n + 1 WHERE host_id = NEW.host_id;
    INSERT INTO ssh_access_routes(host_id, connection_number, ssh_connection_id)
    VALUES(NEW.host_id, n, ssh_id);
    RETURN NEW;
END;
$$;

CREATE TRIGGER agent_access_number AFTER INSERT ON agents
    FOR EACH ROW EXECUTE FUNCTION allocate_ssh_access_route();
CREATE TRIGGER ssh_access_number AFTER INSERT ON ssh_connections
    FOR EACH ROW EXECUTE FUNCTION allocate_ssh_access_route();

-- Inventory only. Consumers must filter by the authenticated user's grants.
-- An ambiguous legacy Agent binding stays visible with a NULL binding so
-- that an abbreviated login cannot silently fall through to SSH.
CREATE VIEW ssh_access_targets AS
SELECT h.id AS host_id, h.name AS host_name, h.access_number,
       r.connection_number, r.ssh_connection_id, s.name AS connection_name,
       s.username AS remote_user,
       CASE WHEN r.ssh_connection_id IS NULL THEN a.identity ELSE s.trust_version::text END AS binding
FROM hosts h JOIN ssh_access_routes r ON r.host_id = h.id
LEFT JOIN ssh_connections s ON s.id = r.ssh_connection_id AND s.host_id = h.id
LEFT JOIN LATERAL (
    SELECT count(*) AS identities, CASE WHEN count(*) = 1 THEN min(id) END AS identity
    FROM agents WHERE host_id = h.id AND revoked_at IS NULL
) a ON r.ssh_connection_id IS NULL
WHERE h.removed_at IS NULL AND (s.id IS NOT NULL OR a.identities > 0);

CREATE TABLE ssh_gateway_keys (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL CHECK (char_length(name) BETWEEN 1 AND 64),
    algorithm text NOT NULL,
    fingerprint text NOT NULL,
    public_key bytea NOT NULL CHECK (octet_length(public_key) BETWEEN 1 AND 8192),
    created_at timestamptz NOT NULL DEFAULT now(),
    last_used_at timestamptz,
    UNIQUE (user_id, name),
    UNIQUE (user_id, fingerprint)
);

-- One shared policy. The encrypted Ed25519 seed is created on first save.
CREATE TABLE ssh_gateway_server (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version uuid NOT NULL DEFAULT gen_random_uuid(),
    enabled boolean NOT NULL DEFAULT false,
    listen_ip inet NOT NULL DEFAULT '127.0.0.1',
    listen_port integer NOT NULL DEFAULT 2222 CHECK (listen_port BETWEEN 1 AND 65535),
    public_host text NOT NULL DEFAULT '',
    public_port integer NOT NULL DEFAULT 2222 CHECK (public_port BETWEEN 1 AND 65535),
    public_key_auth boolean NOT NULL DEFAULT true,
    keyboard_interactive boolean NOT NULL DEFAULT false,
    idle_minutes integer NOT NULL DEFAULT 30 CHECK (idle_minutes BETWEEN 1 AND 1440),
    max_connections_per_user integer NOT NULL DEFAULT 20 CHECK (max_connections_per_user BETWEEN 1 AND 100),
    host_key bytea,
    CHECK (public_key_auth OR keyboard_interactive),
    CHECK (NOT enabled OR (public_host <> '' AND host_key IS NOT NULL))
);
INSERT INTO ssh_gateway_server (version) VALUES ('00000000-0000-0000-0000-000000000001');

-- A short lease lets other Panels enforce the same quota and disconnect a
-- session. A crashed instance cannot keep a slot indefinitely.
CREATE TABLE ssh_gateway_sessions (
    id uuid PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    source_ip inet NOT NULL,
    method text NOT NULL,
    fingerprint text NOT NULL,
    connected_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    lease_until timestamptz NOT NULL DEFAULT clock_timestamp() + interval '20 seconds',
    host_id bigint,
    connection_number bigint,
    binding text,
    CHECK ((host_id IS NULL) = (connection_number IS NULL)),
    FOREIGN KEY (host_id,connection_number) REFERENCES ssh_access_routes(host_id,connection_number) ON DELETE CASCADE
);
CREATE INDEX ssh_gateway_sessions_user ON ssh_gateway_sessions(user_id, lease_until);
CREATE INDEX ssh_gateway_sessions_expiry ON ssh_gateway_sessions(lease_until);

-- External listeners require an explicit server setting. For saved SSH
-- routes the operator also confirms the sshd configuration on this target.
ALTER TABLE ssh_gateway_server ADD COLUMN allow_external_listen boolean NOT NULL DEFAULT false;

CREATE TABLE ssh_gateway_listener_policies (
    connection_id bigint PRIMARY KEY REFERENCES ssh_connections(id) ON DELETE CASCADE,
    binding uuid NOT NULL,
    gateway_ports text NOT NULL CHECK (gateway_ports IN ('', 'no', 'clientspecified')),
    version uuid NOT NULL DEFAULT gen_random_uuid()
);

-- Never restore a listener from this list. Only the owning transport holds
-- the socket. The session lease bounds its visibility after a Panel crash.
CREATE TABLE ssh_gateway_listeners (
    id uuid PRIMARY KEY,
    session_id uuid NOT NULL REFERENCES ssh_gateway_sessions(id) ON DELETE CASCADE,
    address inet NOT NULL,
    port integer NOT NULL CHECK (port BETWEEN 1 AND 65535),
    UNIQUE (session_id, address, port)
);

-- The SSH user CA and the SSH host key are independent. The CA seed is
-- encrypted by the Panel vault and is never part of a client response.
CREATE TABLE ssh_gateway_ca (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    version uuid NOT NULL DEFAULT gen_random_uuid(),
    enabled boolean NOT NULL DEFAULT false,
    default_minutes integer NOT NULL DEFAULT 30,
    max_minutes integer NOT NULL DEFAULT 1440 CHECK (max_minutes BETWEEN 1 AND 1440),
    private_seed bytea,
    public_key bytea,
    CHECK (default_minutes BETWEEN 1 AND max_minutes),
    CHECK ((private_seed IS NULL) = (public_key IS NULL)),
    CHECK (NOT enabled OR public_key IS NOT NULL)
);
INSERT INTO ssh_gateway_ca (version) VALUES ('00000000-0000-0000-0000-000000000001');

-- id is also the OpenSSH serial. Keep the original route identity even if
-- inventory is later renamed, removed or replaced.
CREATE TABLE ssh_gateway_certificates (
    id bigint PRIMARY KEY CHECK (id > 0),
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    grant_id bigint NOT NULL REFERENCES mcp_grants(id) ON DELETE CASCADE,
    host_id bigint NOT NULL,
    host_name text NOT NULL,
    connection_number bigint NOT NULL,
    ssh_connection_id bigint,
    remote_user text NOT NULL,
    binding text NOT NULL CHECK (binding <> ''),
    login text NOT NULL,
    fingerprint text NOT NULL,
    certificate_hash bytea NOT NULL CHECK (octet_length(certificate_hash) = 32),
    issued_at timestamptz NOT NULL,
    expires_at timestamptz NOT NULL CHECK (expires_at > issued_at),
    revoked_at timestamptz,
    UNIQUE (user_id, fingerprint)
);
CREATE INDEX ssh_gateway_certificates_owner ON ssh_gateway_certificates(user_id, issued_at DESC, id DESC);
CREATE INDEX ssh_gateway_certificates_grant ON ssh_gateway_certificates(grant_id, issued_at DESC, id DESC);
ALTER TABLE ssh_gateway_sessions ADD COLUMN certificate_id bigint REFERENCES ssh_gateway_certificates(id) ON DELETE CASCADE;
CREATE INDEX ssh_gateway_sessions_certificate ON ssh_gateway_sessions(certificate_id) WHERE certificate_id IS NOT NULL;

-- A certificate follows its issuing grant, not the short-lived OAuth access
-- token. Login and each live channel also require current terminal access.
CREATE VIEW ssh_gateway_certificate_status AS
SELECT c.*, g.client_name, CASE
    WHEN c.revoked_at IS NOT NULL OR NOT ca.enabled OR g.revoked_at IS NOT NULL THEN 'revoked'
    WHEN least(c.expires_at, g.expires_at) <= clock_timestamp() THEN 'expired'
    WHEN NOT m.enabled OR g.issued_at IS NULL OR NOT u.enabled OR u.removed_at IS NOT NULL
         OR u.security_version <> g.security_version
         OR NOT ('ssh.certificates' = ANY(string_to_array(g.scopes, ' ')))
         OR NOT (g.all_resources OR g.host_ids ? c.host_id::text)
         OR NOT EXISTS (SELECT 1 FROM ssh_access_targets t
             WHERE t.host_id = c.host_id AND t.connection_number = c.connection_number
               AND t.ssh_connection_id IS NOT DISTINCT FROM c.ssh_connection_id AND t.binding = c.binding)
        THEN 'revoked'
    ELSE 'active'
END AS status
FROM ssh_gateway_certificates c
JOIN users u ON u.id = c.user_id
JOIN mcp_grants g ON g.id = c.grant_id AND g.user_id = u.id
JOIN mcp_settings m ON m.singleton
JOIN ssh_gateway_ca ca ON ca.singleton;

-- This switch is independent of web login, terminal grants and MCP scopes.
ALTER TABLE users ADD COLUMN ssh_access_enabled boolean NOT NULL DEFAULT false;

-- A stored, indexed projection keeps pagination and detail lookup independent
-- of the current resource names and of expiring execution/conversation rows.
-- The original action, target and detail are never overwritten. Only IDs
-- generated by the server can join events. Unmatched events stand alone.
CREATE FUNCTION audit_operation_key(event_id bigint, actor text, action text, target text, detail jsonb)
RETURNS text LANGUAGE sql IMMUTABLE PARALLEL SAFE AS $$
  SELECT COALESCE(
    COALESCE('id:' || NULLIF(detail->>'actor_id',''), 'actor:' || actor) || '/' ||
    COALESCE(NULLIF(detail->>'operation_id',''), CASE
      WHEN action LIKE 'database.sql.%' THEN 'sql:' || NULLIF(NULLIF(detail->>'execution_id',''),'0')
      WHEN action LIKE 'database.transaction.%' THEN 'txn:' || NULLIF(NULLIF(detail->>'transaction_id',''),'0')
      WHEN action = 'database.result.edit' THEN 'edit:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('database.result.close_requested','database.result.close') THEN 'cursor:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('ai.chat.start','ai.chat.finish') THEN 'turn:' || substring(detail->>'context' from '^turn=([1-9][0-9]*) ')
      WHEN action IN ('ai.tool.start','ai.tool.finish') THEN 'tool:' || substring(detail->>'context' from '^tool=([1-9][0-9]*)( |$)')
      WHEN action IN ('mcp.tool.start','mcp.tool.finish') THEN 'exec:' || substring(detail->>'context' from ' call_id=([1-9][0-9]*) duration_ms=[0-9]+$')
      WHEN action IN ('ai.execution.notification','ai.execution.result_consumed')
        THEN 'exec:' || substring(detail->>'context' from '^execution=([1-9][0-9]*)( |$)')
      WHEN action IN ('execution.admission.denied','ai.personal_access.allowed','ai.personal_access.denied') THEN 'tool:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('execution.completed','execution.failed','execution.cancelled','execution.unknown','execution.reconciled','execution.dispatched')
        OR action LIKE 'execution.policy.%' OR action LIKE 'execution.approval.%' OR action LIKE 'execution.review.%'
        OR starts_with(action,'execution.file_undo.') THEN 'exec:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('execution.session.opening','execution.session.retired') THEN 'execution.session:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('execution.private_input.request','execution.private_input.submit') THEN 'input:' || NULLIF(NULLIF(target,''),'0')
      WHEN action = 'agent.update' AND COALESCE(detail->>'change_kind','') <> 'resolved' THEN 'update:' || NULLIF(NULLIF(target,''),'0')
      WHEN action IN ('terminal.open.requested','terminal.open.dispatched','terminal.open','terminal.close',
          'rdp.open.requested','rdp.open','rdp.close','vnc.open.requested','vnc.open','vnc.close')
        THEN split_part(action,'.',1) || ':' || NULLIF(detail->>'session_id','')
      WHEN action IN ('ssh.terminal.open.requested','ssh.terminal.open.failed','ssh.terminal.opened','ssh.terminal.close',
          'ssh.session.requested','ssh.session.failed','ssh.forward.requested','ssh.forward.failed')
        THEN 'ssh.' || split_part(action,'.',2) || ':' || NULLIF(detail->>'session_id','')
      WHEN action IN ('ssh_gateway.login','ssh_gateway.bind','ssh_gateway.close')
        THEN 'ssh_gateway.session:' || NULLIF(detail->>'session_id','')
      WHEN action IN ('ssh_gateway.exec.open','ssh_gateway.exec.close','ssh_gateway.sftp.open','ssh_gateway.sftp.close',
          'ssh_gateway.forward.open','ssh_gateway.forward.close','ssh_gateway.reverse.open','ssh_gateway.reverse.close')
        THEN 'ssh_gateway.' || split_part(action,'.',2) || ':' || substring(detail->>'context' from ' stream=([0-9a-f-]{36})( |$)')
      WHEN action IN ('ssh_gateway.listen.open','ssh_gateway.listen.close')
        THEN 'ssh_gateway.listen:' || substring(detail->>'context' from ' listener=([0-9a-f-]{36})( |$)')
      WHEN action LIKE 'files.%' AND detail->>'session_id' ~ '^[1-9][0-9]*$' THEN 'exec:' || (detail->>'session_id')
      WHEN action LIKE 'files.%' THEN 'transfer:' || NULLIF(detail->>'session_id','')
    END), 'event:' || event_id::text)
$$;

-- Keep the full top-level transaction ID for new events. Pre-upgrade
-- history predates every operation snapshot and needs no backfill.
ALTER TABLE audit_logs ADD COLUMN insert_xid xid8;
ALTER TABLE audit_logs ALTER COLUMN insert_xid SET DEFAULT pg_current_xact_id();

-- Capture surviving unique pre-upgrade tool bindings once. The foreign
-- key on execution_operations can later be cleared when a chat is deleted.
-- No event payload, principal, time or action is changed.
ALTER TABLE audit_logs ADD COLUMN legacy_tool_id bigint;
UPDATE audit_logs a SET legacy_tool_id = op.tool_id
FROM execution_operations op
WHERE op.tool_id IS NOT NULL AND a.detail->>'actor_id' = op.user_id::text
  AND audit_operation_key(a.id,a.actor,a.action,a.target,a.detail)
      = 'id:' || op.user_id::text || '/exec:' || op.id::text;

ALTER TABLE audit_logs ADD COLUMN operation_key text GENERATED ALWAYS AS (
    COALESCE('id:' || (detail->>'actor_id') || '/tool:' || legacy_tool_id::text,
             audit_operation_key(id, actor, action, target, detail))
) STORED;
CREATE INDEX idx_audit_logs_operation ON audit_logs (operation_key, created_at, id);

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

-- A single separately enrolled connector. Only digests of enrollment
-- tokens and client public keys are stored here.
CREATE TABLE ai_workspace_node (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    token_hash text,
    expires_at timestamptz,
    identity text,
    key_hash text,
    settings jsonb NOT NULL DEFAULT '{}',
    version text NOT NULL DEFAULT '',
    protocol integer NOT NULL DEFAULT 0,
    last_seen_at timestamptz
);
INSERT INTO ai_workspace_node DEFAULT VALUES;

-- A deleted chat leaves a durable tombstone until the connector confirms
-- deletion. Never derive a storage name from an externally supplied path.
CREATE TABLE ai_workspace_volumes (
    workspace_id text PRIMARY KEY CHECK (workspace_id ~ '^[0-9a-f]{32}$'),
    conversation_id bigint UNIQUE REFERENCES ai_conversations(id) ON DELETE SET NULL,
    retry_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX ai_workspace_cleanup ON ai_workspace_volumes(retry_at) WHERE conversation_id IS NULL;

ALTER TABLE execution_sessions
    DROP CONSTRAINT execution_sessions_transport_check,
    DROP CONSTRAINT execution_sessions_resource_kind_check,
    ADD CONSTRAINT execution_sessions_transport_check CHECK (transport IN ('agent','ssh','database','workspace')),
    ADD CONSTRAINT execution_sessions_resource_kind_check CHECK (resource_kind IN ('host','database','workspace')),
    ADD CONSTRAINT execution_sessions_workspace_check CHECK (
        (transport='workspace') = (resource_kind='workspace')
        AND (transport<>'workspace' OR conversation_id IS NULL OR resource_id=conversation_id)
    );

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

CREATE TABLE ai_library_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    max_bytes bigint NOT NULL DEFAULT 1073741824 CHECK (max_bytes BETWEEN 1048576 AND 1073741824),
    quota_bytes bigint NOT NULL DEFAULT 10737418240 CHECK (quota_bytes BETWEEN 1048576 AND 1099511627776),
    retention_days integer NOT NULL DEFAULT 0 CHECK (retention_days BETWEEN 0 AND 36500),
    retention_start timestamptz
);
INSERT INTO ai_library_settings DEFAULT VALUES;

CREATE TABLE ai_library_files (
    id bigint PRIMARY KEY,
    user_id bigint NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name text NOT NULL,
    media_type text NOT NULL,
    source text NOT NULL CHECK (source IN ('upload','delivery')),
    size_bytes bigint NOT NULL CHECK (size_bytes BETWEEN 0 AND 1073741824),
    origin_host bigint NOT NULL DEFAULT 0,
    object_name text UNIQUE CHECK (object_name ~ '^[0-9a-f]{32}$'),
    wrapped_key bytea,
    created_at timestamptz NOT NULL DEFAULT clock_timestamp(),
    CHECK ((object_name IS NULL) = (wrapped_key IS NULL))
);
CREATE INDEX ai_library_user ON ai_library_files(user_id,created_at DESC,id DESC);

-- A file may be reused by multiple turns and conversations. Keep the
-- reference after explicit deletion so history can show a placeholder.
CREATE TABLE ai_library_refs (
    file_id bigint NOT NULL REFERENCES ai_library_files(id) ON DELETE CASCADE,
    conversation_id bigint NOT NULL REFERENCES ai_conversations(id) ON DELETE CASCADE,
    turn_id bigint REFERENCES ai_turns(id) ON DELETE CASCADE,
    kind text NOT NULL CHECK (kind IN ('image','attachment','delivery')),
    position integer NOT NULL DEFAULT 0,
    UNIQUE (file_id,conversation_id,turn_id,kind)
);
CREATE INDEX ai_library_turn ON ai_library_refs(turn_id);
CREATE INDEX ai_library_conversation ON ai_library_refs(conversation_id);

-- Retain deletion work across crashes, including cascading account deletes.
CREATE TABLE ai_library_gc (
    object_name text PRIMARY KEY
);
CREATE FUNCTION ai_library_enqueue() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF OLD.object_name IS NOT NULL THEN
        INSERT INTO ai_library_gc VALUES (OLD.object_name) ON CONFLICT DO NOTHING;
    END IF;
    RETURN NULL;
END
$$;
CREATE TRIGGER ai_library_unlink AFTER DELETE OR UPDATE OF object_name ON ai_library_files
FOR EACH ROW EXECUTE FUNCTION ai_library_enqueue();

-- Durable confirmation guard. Set before dispatch, clear after acknowledged unpin.
ALTER TABLE ai_workspace_volumes ADD COLUMN pin_guard text NOT NULL DEFAULT '';
