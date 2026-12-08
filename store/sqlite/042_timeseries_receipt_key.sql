ALTER TABLE timeseries_points ADD COLUMN receipt_key TEXT;
CREATE UNIQUE INDEX timeseries_receipt_key ON timeseries_points(tenant, endpoint, path, receipt_key) WHERE receipt_key IS NOT NULL;
