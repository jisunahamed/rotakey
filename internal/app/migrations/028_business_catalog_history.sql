CREATE TABLE business_catalog_snapshots (
 revision TEXT PRIMARY KEY,
 cards BYTEA NOT NULL,
 created_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE business_catalog_state (
 singleton BOOLEAN PRIMARY KEY DEFAULT TRUE CHECK (singleton),
 revision TEXT REFERENCES business_catalog_snapshots(revision),
 metadata JSONB NOT NULL
);

ALTER TABLE business_audit ADD COLUMN details JSONB;
CREATE INDEX business_audit_recent ON business_audit(business_id, id DESC);

CREATE TABLE business_catalog_identities (
 upstream_id TEXT PRIMARY KEY,
 public_id TEXT UNIQUE,
 public_name TEXT NOT NULL
);
