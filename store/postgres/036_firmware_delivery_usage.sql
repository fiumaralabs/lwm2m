CREATE TABLE firmware_delivery_usage (
    tenant TEXT NOT NULL,
    day TEXT NOT NULL,
    bytes BIGINT NOT NULL,
    PRIMARY KEY (tenant, day)
);
