CREATE TABLE oscore_credentials (
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    params BYTEA NOT NULL,
    updated_at TIMESTAMPTZ NOT NULL,
    recipient_id BYTEA NOT NULL,
    master_secret BYTEA NOT NULL,
    id_context BYTEA NOT NULL,
    sender_id BYTEA NOT NULL,
    salt_sha256 BYTEA NOT NULL,
    salt_sha384 BYTEA NOT NULL,
    salt_sha512 BYTEA NOT NULL,
    PRIMARY KEY (tenant, endpoint),
    CONSTRAINT oscore_recipient UNIQUE (recipient_id),
    CONSTRAINT oscore_sender_sha256 UNIQUE (master_secret, id_context, sender_id, salt_sha256),
    CONSTRAINT oscore_sender_sha384 UNIQUE (master_secret, id_context, sender_id, salt_sha384),
    CONSTRAINT oscore_sender_sha512 UNIQUE (master_secret, id_context, sender_id, salt_sha512)
);
