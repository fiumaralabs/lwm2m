CREATE TABLE event_heads (tenant TEXT PRIMARY KEY, sequence BIGINT NOT NULL DEFAULT 0, low BIGINT NOT NULL DEFAULT 0);
CREATE TABLE events (tenant TEXT NOT NULL, sequence BIGINT NOT NULL, type TEXT NOT NULL, device TEXT NOT NULL, stamp BIGINT NOT NULL, body TEXT NOT NULL, data BYTEA, receipt_key TEXT, PRIMARY KEY (tenant, sequence));
CREATE INDEX events_device ON events (tenant, device, sequence);
CREATE INDEX events_expiry ON events (tenant, stamp);
CREATE UNIQUE INDEX events_receipt_key ON events (tenant, receipt_key) WHERE receipt_key IS NOT NULL;
