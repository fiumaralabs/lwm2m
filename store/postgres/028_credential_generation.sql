CREATE TABLE credential_generations (
    tenant TEXT NOT NULL, endpoint TEXT NOT NULL, generation BYTEA NOT NULL,
    PRIMARY KEY (tenant, endpoint)
);
INSERT INTO credential_generations SELECT tenant, endpoint, uuid_send(gen_random_uuid()) FROM devices;

CREATE FUNCTION device_credential_generation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'INSERT' THEN
        INSERT INTO credential_generations VALUES (NEW.tenant, NEW.endpoint, uuid_send(gen_random_uuid()));
        RETURN NEW;
    END IF;
    DELETE FROM credential_generations WHERE tenant=OLD.tenant AND endpoint=OLD.endpoint;
    RETURN OLD;
END $$;
CREATE TRIGGER device_credential_generation AFTER INSERT OR DELETE ON devices
    FOR EACH ROW EXECUTE FUNCTION device_credential_generation();

CREATE FUNCTION security_credential_generation() RETURNS trigger LANGUAGE plpgsql AS $$
DECLARE ep TEXT;
BEGIN
    IF TG_OP = 'DELETE' THEN ep := OLD.endpoint; ELSE ep := NEW.endpoint; END IF;
    UPDATE credential_generations SET generation=uuid_send(gen_random_uuid()) WHERE endpoint=ep;
    IF TG_OP <> 'INSERT' THEN
        DELETE FROM dtls_sessions WHERE
            (OLD.psk_identity <> '' AND identity = 'psk:' || OLD.psk_identity) OR
            (OLD.x509 AND identity = 'x509:' || OLD.endpoint);
    END IF;
    IF TG_OP = 'DELETE' THEN RETURN OLD; END IF;
    RETURN NEW;
END $$;
CREATE TRIGGER security_credential_generation AFTER INSERT OR UPDATE OR DELETE ON security
    FOR EACH ROW EXECUTE FUNCTION security_credential_generation();

CREATE FUNCTION oscore_credential_generation() RETURNS trigger LANGUAGE plpgsql AS $$
BEGIN
    IF TG_OP = 'DELETE' THEN
        UPDATE credential_generations SET generation=uuid_send(gen_random_uuid()) WHERE tenant=OLD.tenant AND endpoint=OLD.endpoint;
        RETURN OLD;
    END IF;
    UPDATE credential_generations SET generation=uuid_send(gen_random_uuid()) WHERE tenant=NEW.tenant AND endpoint=NEW.endpoint;
    RETURN NEW;
END $$;
CREATE TRIGGER oscore_credential_generation AFTER INSERT OR UPDATE OR DELETE ON oscore_credentials
    FOR EACH ROW EXECUTE FUNCTION oscore_credential_generation();
