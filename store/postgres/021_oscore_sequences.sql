CREATE TABLE IF NOT EXISTS oscore_sequences (
    fingerprint BYTEA PRIMARY KEY,
    high BIGINT NOT NULL
);
