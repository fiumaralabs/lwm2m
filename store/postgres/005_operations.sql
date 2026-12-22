CREATE TABLE operations (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    device TEXT NOT NULL,
    status TEXT NOT NULL,
    seq BIGINT NOT NULL,
    body TEXT NOT NULL,
    job_step BIGINT,
    PRIMARY KEY (tenant, id)
);
CREATE INDEX operations_pending ON operations (tenant, device, status, seq);
