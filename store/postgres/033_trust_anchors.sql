CREATE TABLE trust_anchors (tenant TEXT NOT NULL, id TEXT NOT NULL, payload BYTEA NOT NULL, PRIMARY KEY (tenant, id));
CREATE TABLE trust_anchor_fingerprints (tenant TEXT NOT NULL, fingerprint TEXT NOT NULL, anchor_id TEXT NOT NULL, PRIMARY KEY (tenant, fingerprint));
CREATE TABLE trust_anchor_replays (tenant TEXT NOT NULL, key TEXT NOT NULL, payload BYTEA NOT NULL, expires BIGINT NOT NULL, PRIMARY KEY (tenant, key));
