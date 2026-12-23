CREATE TABLE observations (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    device TEXT NOT NULL,
    body TEXT NOT NULL,
    PRIMARY KEY (tenant, id)
);
CREATE INDEX observations_device ON observations(tenant, device, id);
CREATE TABLE observation_receipts (
    tenant TEXT NOT NULL,
    observation_id TEXT NOT NULL,
    receipt_key TEXT NOT NULL,
    PRIMARY KEY (tenant, observation_id, receipt_key),
    FOREIGN KEY (tenant, observation_id) REFERENCES observations(tenant, id) ON DELETE CASCADE
);
