CREATE TABLE security (
    endpoint TEXT PRIMARY KEY NOT NULL,
    psk_identity TEXT NOT NULL,
    psk_key BYTEA,
    x509 BOOLEAN NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL
);
CREATE UNIQUE INDEX security_psk_identity ON security(psk_identity) WHERE psk_identity <> '';
