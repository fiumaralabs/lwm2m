CREATE TABLE IF NOT EXISTS job_claim_leases (
 tenant TEXT NOT NULL, job_id TEXT NOT NULL, device TEXT NOT NULL,
 owner TEXT NOT NULL, expires_at INTEGER NOT NULL,
 PRIMARY KEY (tenant, job_id, device)
);
