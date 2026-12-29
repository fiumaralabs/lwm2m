CREATE TABLE IF NOT EXISTS device_replays (
    tenant TEXT NOT NULL,
    key TEXT NOT NULL,
    status INTEGER NOT NULL,
    header BYTEA NOT NULL,
    body BYTEA NOT NULL,
    expires BIGINT NOT NULL,
    PRIMARY KEY (tenant, key)
);
