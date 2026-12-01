CREATE TABLE business_byok (
 business_id TEXT NOT NULL REFERENCES businesses(id),
 external_id TEXT NOT NULL,
 revision TEXT NOT NULL,
 base_url TEXT NOT NULL,
 secret_cipher BYTEA NOT NULL,
 catalog JSONB NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
 PRIMARY KEY (business_id, external_id)
);

CREATE TABLE business_catalog_webhooks (
 business_id TEXT PRIMARY KEY REFERENCES businesses(id),
 config_id TEXT NOT NULL,
 destination TEXT NOT NULL,
 secret_cipher BYTEA NOT NULL,
 delivered_revision TEXT NOT NULL DEFAULT '',
 last_status INTEGER,
 delivered_at TIMESTAMPTZ,
 next_attempt_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
