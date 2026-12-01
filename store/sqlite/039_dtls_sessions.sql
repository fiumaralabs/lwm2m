CREATE TABLE IF NOT EXISTS dtls_sessions (
    id BLOB PRIMARY KEY NOT NULL,
    secret BLOB NOT NULL,
    identity TEXT NOT NULL,
    expires_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS dtls_sessions_identity ON dtls_sessions(identity);
