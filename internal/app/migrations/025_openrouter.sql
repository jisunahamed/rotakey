-- Catalog and accounting deliberately outlive request-body retention/backup cleanup.
CREATE TABLE openrouter_catalog (
    provider_id TEXT NOT NULL REFERENCES providers(id) ON DELETE CASCADE,
    model_id TEXT NOT NULL,
    metadata JSONB NOT NULL,
    endpoints JSONB,
    refreshed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    endpoints_refreshed_at TIMESTAMPTZ,
    PRIMARY KEY (provider_id, model_id)
);
CREATE TABLE openrouter_usage (
    request_id TEXT PRIMARY KEY,
    provider_id TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    model_alias TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    generation_id TEXT NOT NULL DEFAULT '',
    usage JSONB,
    details JSONB NOT NULL DEFAULT '{}',
    cost_usd NUMERIC,
    charged_usd NUMERIC NOT NULL DEFAULT 0,
    settlement TEXT NOT NULL DEFAULT 'pending',
    delivered BOOLEAN NOT NULL DEFAULT FALSE,
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX openrouter_usage_pending ON openrouter_usage(updated_at) WHERE settlement='pending';
CREATE TABLE openrouter_resources (
    id TEXT PRIMARY KEY,
    request_id TEXT NOT NULL DEFAULT '',
    kind TEXT NOT NULL,
    upstream_id TEXT NOT NULL,
    provider_id TEXT NOT NULL,
    credential_id TEXT NOT NULL,
    model_alias TEXT NOT NULL DEFAULT '',
    state JSONB NOT NULL DEFAULT '{}',
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
