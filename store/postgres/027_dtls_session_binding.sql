ALTER TABLE dtls_sessions ADD COLUMN tenant TEXT;
ALTER TABLE dtls_sessions ADD COLUMN endpoint TEXT;
ALTER TABLE dtls_sessions ADD COLUMN generation BYTEA;
