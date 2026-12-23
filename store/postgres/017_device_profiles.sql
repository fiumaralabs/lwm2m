CREATE TABLE device_profiles (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    name TEXT NOT NULL,
    observations BYTEA,
    attributes BYTEA,
    on_register BYTEA,
    timeseries BYTEA,
    bootstrap_template BYTEA,
    PRIMARY KEY (tenant, id)
);
CREATE TABLE device_profile_replays (
    tenant TEXT NOT NULL,
    key TEXT NOT NULL,
    body BYTEA NOT NULL,
    expires BIGINT NOT NULL,
    PRIMARY KEY (tenant, key)
);
CREATE INDEX device_profile_replays_expires_idx ON device_profile_replays (expires);
