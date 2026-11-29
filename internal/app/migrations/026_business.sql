CREATE TABLE businesses (
 id TEXT PRIMARY KEY,
 name TEXT NOT NULL,
 workspace_id UUID NOT NULL UNIQUE,
 management_cipher BYTEA NOT NULL,
 token_hash BYTEA,
 verified_at TIMESTAMPTZ,
 workspace_writes BOOLEAN NOT NULL DEFAULT FALSE,
 max_running INTEGER NOT NULL DEFAULT 32 CHECK (max_running > 0),
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE TABLE business_users (
 id TEXT PRIMARY KEY,
 business_id TEXT NOT NULL REFERENCES businesses(id),
 external_id TEXT NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 UNIQUE (business_id, external_id)
);
CREATE TABLE business_keys (
 business_id TEXT NOT NULL REFERENCES businesses(id),
 hash TEXT NOT NULL,
 user_id TEXT NOT NULL REFERENCES business_users(id),
 secret_cipher BYTEA NOT NULL,
 status TEXT NOT NULL,
 spend_limit NUMERIC NOT NULL,
 expires_at TIMESTAMPTZ,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY (business_id, hash)
);
CREATE UNIQUE INDEX business_keys_current ON business_keys(user_id)
 WHERE status IN ('active','disabled','revocation_pending');
CREATE TABLE business_provisions (
 business_id TEXT NOT NULL REFERENCES businesses(id),
 idempotency_hash BYTEA NOT NULL,
 user_id TEXT NOT NULL REFERENCES business_users(id),
 payload_hash BYTEA NOT NULL,
 upstream_name TEXT NOT NULL,
 state TEXT NOT NULL,
 key_hash TEXT,
 response_cipher BYTEA,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY (business_id, idempotency_hash)
);
CREATE UNIQUE INDEX business_provisions_pending ON business_provisions(user_id)
 WHERE state IN ('creating','pending_reconciliation');
CREATE TABLE business_resources (
 business_id TEXT NOT NULL REFERENCES businesses(id),
 resource_id TEXT NOT NULL,
 user_id TEXT NOT NULL REFERENCES business_users(id),
 key_hash TEXT NOT NULL,
 kind TEXT NOT NULL,
 request_id TEXT NOT NULL,
 state TEXT NOT NULL DEFAULT '',
 checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY (business_id, resource_id)
);
CREATE INDEX business_resources_jobs ON business_resources(checked_at) WHERE kind IN ('videos','batches');
CREATE TABLE business_usage (
 request_id TEXT PRIMARY KEY,
 business_id TEXT NOT NULL REFERENCES businesses(id),
 user_id TEXT NOT NULL REFERENCES business_users(id),
 key_hash TEXT NOT NULL,
 endpoint TEXT NOT NULL,
 model TEXT NOT NULL DEFAULT '',
 status_code INTEGER,
 generation_id TEXT NOT NULL DEFAULT '',
 usage JSONB,
 cost_usd NUMERIC,
 settlement TEXT NOT NULL DEFAULT 'pending',
 delivered BOOLEAN,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 checked_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX business_usage_lookup ON business_usage(business_id, user_id, created_at);
CREATE INDEX business_usage_pending ON business_usage(checked_at) WHERE settlement='pending';
CREATE TABLE business_audit (
 id BIGSERIAL PRIMARY KEY,
 business_id TEXT NOT NULL REFERENCES businesses(id),
 action TEXT NOT NULL,
 subject TEXT NOT NULL DEFAULT '',
 status INTEGER NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
