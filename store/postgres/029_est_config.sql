CREATE TABLE est_configs (
    tenant TEXT PRIMARY KEY,
    enabled BOOLEAN NOT NULL,
    certificate TEXT NOT NULL,
    private_key TEXT NOT NULL,
    validity_days BIGINT NOT NULL,
    selector TEXT NOT NULL
);
