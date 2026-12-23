CREATE TABLE bootstrap_configs (
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    config BYTEA NOT NULL,
    PRIMARY KEY (tenant, endpoint)
);
