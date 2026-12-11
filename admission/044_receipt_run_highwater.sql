ALTER TABLE admission_receipt_runs ADD COLUMN high_water_ns INTEGER NOT NULL DEFAULT 0;
-- Legacy receipts cannot be assigned reliably to runs, so use the global
-- durable maximum for every open run. Overcoverage is safer than a false gap-free window.
UPDATE admission_receipt_runs
SET high_water_ns = MAX(high_water_ns,
    COALESCE((SELECT MAX(accepted_at) FROM admission_uplink_receipts), 0),
    COALESCE((SELECT MAX(to_ns) FROM admission_receipt_gaps), 0))
WHERE closed = 0;
