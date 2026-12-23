CREATE TABLE jobs (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    payload BYTEA NOT NULL,
    PRIMARY KEY (tenant, id)
);
