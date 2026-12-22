CREATE TABLE webhooks (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    body BYTEA NOT NULL,
    PRIMARY KEY (tenant, id)
);
CREATE TABLE webhook_replays (
    tenant TEXT NOT NULL,
    target TEXT NOT NULL,
    key TEXT NOT NULL,
    body BYTEA NOT NULL,
    expires BIGINT NOT NULL,
    PRIMARY KEY (tenant, target, key)
);
CREATE INDEX webhook_replays_expiry ON webhook_replays(expires);
