CREATE TABLE job_replays (
    tenant TEXT NOT NULL,
    key TEXT NOT NULL,
    body BYTEA NOT NULL,
    expires BIGINT NOT NULL,
    PRIMARY KEY (tenant, key)
);
