CREATE TABLE audit_log (
    sequence BIGINT GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    tenant TEXT NOT NULL,
    body TEXT NOT NULL,
    request_id TEXT NOT NULL
);
CREATE INDEX audit_log_tenant_sequence ON audit_log(tenant, sequence);
