CREATE TABLE IF NOT EXISTS dtls_sessions (
    id BLOB PRIMARY KEY NOT NULL,
    secret BLOB NOT NULL,
    identity TEXT NOT NULL,
    expires_ns INTEGER NOT NULL
);
CREATE INDEX IF NOT EXISTS dtls_sessions_identity ON dtls_sessions(identity);
CREATE TABLE IF NOT EXISTS dtls_session_bindings (
 id BLOB PRIMARY KEY NOT NULL, tenant TEXT NOT NULL, endpoint TEXT NOT NULL, generation BLOB NOT NULL
);
CREATE TRIGGER IF NOT EXISTS dtls_session_binding_delete AFTER DELETE ON dtls_sessions BEGIN
 DELETE FROM dtls_session_bindings WHERE id=OLD.id;
END;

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
