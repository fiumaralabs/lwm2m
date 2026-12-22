CREATE TABLE device_create_outcomes (
    tenant TEXT NOT NULL,
    operation_id TEXT NOT NULL,
    fingerprint TEXT NOT NULL,
    status TEXT NOT NULL,
    reason TEXT NOT NULL,
    payload JSONB NOT NULL,
    device_payload JSONB,
    created_at TIMESTAMPTZ NOT NULL,
    PRIMARY KEY (tenant, operation_id)
);
