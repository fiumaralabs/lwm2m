CREATE TABLE bootstrap_credentials (
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    identity TEXT NOT NULL CONSTRAINT bootstrap_credentials_identity_unique UNIQUE,
    key BYTEA,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (tenant, endpoint)
);
