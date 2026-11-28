CREATE TABLE IF NOT EXISTS webhook_delivery_counts (
    tenant TEXT NOT NULL, webhook TEXT NOT NULL, event TEXT NOT NULL, attempt INTEGER NOT NULL,
    PRIMARY KEY (tenant, webhook, event)
);
CREATE TABLE IF NOT EXISTS webhook_deliveries (
    seq INTEGER PRIMARY KEY AUTOINCREMENT, tenant TEXT NOT NULL, webhook TEXT NOT NULL,
    id TEXT NOT NULL, body BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS webhook_deliveries_scope ON webhook_deliveries(tenant, webhook, seq);
