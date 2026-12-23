CREATE TABLE bootstrap_sessions (
    seq BIGSERIAL PRIMARY KEY,
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    payload BYTEA NOT NULL
);
CREATE INDEX bootstrap_sessions_device ON bootstrap_sessions (tenant, endpoint, seq DESC);
