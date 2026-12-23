CREATE TABLE dtls_sessions (
    id BYTEA PRIMARY KEY,
    secret BYTEA NOT NULL,
    identity TEXT NOT NULL,
    expires_ns BIGINT NOT NULL
);

CREATE INDEX dtls_sessions_identity_idx ON dtls_sessions (identity);
