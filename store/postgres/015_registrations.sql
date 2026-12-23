CREATE TABLE registrations (
    id TEXT PRIMARY KEY,
    endpoint TEXT NOT NULL UNIQUE,
    payload BYTEA NOT NULL
);
