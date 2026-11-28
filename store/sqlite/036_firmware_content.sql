CREATE TABLE IF NOT EXISTS firmware_content (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    content BLOB NOT NULL,
    PRIMARY KEY (tenant, id)
);
CREATE TRIGGER IF NOT EXISTS firmware_content_delete AFTER DELETE ON firmware
BEGIN
    DELETE FROM firmware_content WHERE tenant=OLD.tenant AND id=OLD.id;
END;
