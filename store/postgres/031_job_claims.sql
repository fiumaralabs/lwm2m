CREATE TABLE job_claim_leases (
    tenant TEXT NOT NULL,
    job_id TEXT NOT NULL,
    device TEXT NOT NULL,
    owner TEXT NOT NULL,
    expires_at BIGINT NOT NULL,
    PRIMARY KEY (tenant, job_id, device),
    FOREIGN KEY (tenant, job_id, device) REFERENCES job_tasks(tenant, job_id, device) ON DELETE CASCADE
);
