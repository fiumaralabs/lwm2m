CREATE TABLE uplink_watermark (
    id INTEGER PRIMARY KEY CHECK (id = 1),
    start_ns BIGINT NOT NULL,
    watermark_ns BIGINT NOT NULL
);

CREATE TABLE notify_pending_receipts (
    tenant TEXT NOT NULL,
    endpoint TEXT NOT NULL,
    exchange TEXT NOT NULL,
    accepted_ns BIGINT NOT NULL,
    PRIMARY KEY (tenant, endpoint, exchange)
);
CREATE INDEX notify_pending_receipts_accepted ON notify_pending_receipts (accepted_ns);
