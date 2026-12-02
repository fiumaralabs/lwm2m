CREATE TABLE IF NOT EXISTS credential_generations (
 tenant TEXT NOT NULL, endpoint TEXT NOT NULL, generation BLOB NOT NULL,
 PRIMARY KEY (tenant, endpoint)
);
INSERT OR IGNORE INTO credential_generations SELECT tenant, endpoint, randomblob(16) FROM devices;
CREATE TRIGGER IF NOT EXISTS credential_gen_device_insert AFTER INSERT ON devices BEGIN
 INSERT OR REPLACE INTO credential_generations VALUES (NEW.tenant, NEW.endpoint, randomblob(16));
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_device_delete AFTER DELETE ON devices BEGIN
 DELETE FROM credential_generations WHERE tenant=OLD.tenant AND endpoint=OLD.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_security_insert AFTER INSERT ON security BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE endpoint=NEW.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_security_update AFTER UPDATE ON security BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE endpoint=NEW.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_security_delete AFTER DELETE ON security BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE endpoint=OLD.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_oscore_insert AFTER INSERT ON oscore_credentials BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE tenant=NEW.tenant AND endpoint=NEW.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_oscore_update AFTER UPDATE ON oscore_credentials BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE tenant=NEW.tenant AND endpoint=NEW.endpoint;
END;
CREATE TRIGGER IF NOT EXISTS credential_gen_oscore_delete AFTER DELETE ON oscore_credentials BEGIN
 UPDATE credential_generations SET generation=randomblob(16) WHERE tenant=OLD.tenant AND endpoint=OLD.endpoint;
END;
