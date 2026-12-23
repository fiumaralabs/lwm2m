CREATE TABLE firmware (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    payload BYTEA NOT NULL,
    PRIMARY KEY (tenant, id)
);
CREATE INDEX firmware_id ON firmware (id);
CREATE TABLE firmware_content (
    tenant TEXT NOT NULL,
    id TEXT NOT NULL,
    content BYTEA NOT NULL,
    PRIMARY KEY (tenant, id),
    FOREIGN KEY (tenant, id) REFERENCES firmware (tenant, id) ON DELETE CASCADE
);
