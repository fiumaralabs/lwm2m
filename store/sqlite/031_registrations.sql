CREATE TABLE IF NOT EXISTS registrations (
    id TEXT PRIMARY KEY,
    endpoint TEXT NOT NULL UNIQUE,
    payload BLOB NOT NULL
);
CREATE INDEX IF NOT EXISTS registrations_sms_idx ON registrations (
    replace(replace(replace(json_extract(CAST(payload AS TEXT), '$.Registration.SMS'), '+', ''), ' ', ''), '-', '')
);
