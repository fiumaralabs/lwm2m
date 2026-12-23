CREATE TABLE tenants (
    store_key TEXT PRIMARY KEY,
    payload JSONB NOT NULL
);

INSERT INTO tenants (store_key, payload)
VALUES ('default', '{"id":"default","name":"default","status":"active","limits":{"devices":0,"operationsPerMinute":0,"eventsPerSecond":0,"firmwareStorageBytes":0,"timeseriesRetentionDays":0}}');
