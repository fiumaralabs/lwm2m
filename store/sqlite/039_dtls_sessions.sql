CREATE TABLE IF NOT EXISTS dtls_sessions (
    id BLOB PRIMARY KEY NOT NULL,
    secret BLOB NOT NULL,
    identity TEXT NOT NULL,
    expires_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS dtls_sessions_identity ON dtls_sessions(identity);

CREATE TRIGGER IF NOT EXISTS dtls_security_delete AFTER DELETE ON security
BEGIN
    DELETE FROM dtls_sessions WHERE (OLD.psk_identity <> '' AND identity = 'psk:' || OLD.psk_identity)
        OR (OLD.x509 AND identity = 'x509:' || OLD.endpoint);
END;
CREATE TRIGGER IF NOT EXISTS dtls_security_update AFTER UPDATE ON security
BEGIN
    DELETE FROM dtls_sessions WHERE (OLD.psk_identity <> '' AND identity = 'psk:' || OLD.psk_identity)
        OR (OLD.x509 AND identity = 'x509:' || OLD.endpoint);
END;
