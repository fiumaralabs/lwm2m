CREATE TABLE api_keys (
    id TEXT PRIMARY KEY,
    tenant TEXT NOT NULL,
    body JSONB NOT NULL
);
CREATE INDEX api_keys_tenant_id ON api_keys (tenant, id);
