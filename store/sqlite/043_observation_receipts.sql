CREATE TABLE IF NOT EXISTS observation_receipts (
    tenant TEXT NOT NULL,
    observation_id TEXT NOT NULL,
    receipt_key TEXT NOT NULL,
    PRIMARY KEY (tenant, observation_id, receipt_key)
);
CREATE TRIGGER IF NOT EXISTS observation_receipts_delete
AFTER DELETE ON observations BEGIN
    DELETE FROM observation_receipts WHERE tenant = OLD.tenant AND observation_id = OLD.id;
END;
