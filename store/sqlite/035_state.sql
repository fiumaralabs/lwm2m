CREATE TABLE IF NOT EXISTS state_values (
    tenant TEXT NOT NULL,
    device TEXT NOT NULL,
    prefix TEXT NOT NULL,
    path TEXT NOT NULL,
    payload TEXT NOT NULL,
    PRIMARY KEY (tenant, device, prefix, path)
);
