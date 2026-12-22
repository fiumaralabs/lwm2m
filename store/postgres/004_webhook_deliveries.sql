CREATE TABLE webhook_delivery_counts (
    tenant TEXT NOT NULL,
    webhook TEXT NOT NULL,
    event TEXT NOT NULL,
    attempt BIGINT NOT NULL,
    PRIMARY KEY (tenant, webhook, event),
    FOREIGN KEY (tenant, webhook) REFERENCES webhooks(tenant, id) ON DELETE CASCADE
);
CREATE TABLE webhook_deliveries (
    seq BIGSERIAL PRIMARY KEY,
    tenant TEXT NOT NULL,
    webhook TEXT NOT NULL,
    id TEXT NOT NULL,
    body BYTEA NOT NULL,
    FOREIGN KEY (tenant, webhook) REFERENCES webhooks(tenant, id) ON DELETE CASCADE
);
CREATE INDEX webhook_deliveries_scope_seq ON webhook_deliveries(tenant, webhook, seq DESC);
CREATE INDEX webhook_deliveries_scope_id ON webhook_deliveries(tenant, webhook, id, seq);
