CREATE TABLE IF NOT EXISTS oscore_credentials (
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    params BLOB NOT NULL,
    updated_at TEXT NOT NULL,
    PRIMARY KEY (tenant, endpoint)
);
CREATE TRIGGER IF NOT EXISTS oscore_credentials_device_delete
AFTER DELETE ON devices BEGIN
    DELETE FROM oscore_credentials WHERE tenant = OLD.tenant AND endpoint = OLD.endpoint;
END;
