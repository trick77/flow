-- The server's own log: every slog record at info or above (http_request only from warn), redacted, so the owner can
-- read what happened without a shell on the host. area names the part of the server that logged it; project, sandbox
-- and session copy the record's attrs of that name for filtering. Bounded by the writer's prune (age and row count).
CREATE TABLE log_records (
    id INTEGER PRIMARY KEY,
    at TEXT NOT NULL,
    level TEXT NOT NULL CHECK (level IN ('INFO', 'WARN', 'ERROR')),
    area TEXT NOT NULL,
    msg TEXT NOT NULL,
    attrs TEXT NOT NULL DEFAULT '{}',
    project TEXT,
    sandbox TEXT,
    session TEXT
);
CREATE INDEX log_records_at ON log_records(at);
CREATE INDEX log_records_area_at ON log_records(area, at);
