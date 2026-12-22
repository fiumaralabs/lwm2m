CREATE TABLE devices (tenant TEXT NOT NULL, endpoint TEXT COLLATE "C" NOT NULL, payload JSONB NOT NULL, last_seen TEXT NOT NULL DEFAULT '', PRIMARY KEY (tenant, endpoint));
