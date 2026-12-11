-- A subscription limit window's state as the provider reported it: one row per change, not per report. The limit
-- belongs to the account, not the session, so the rows of all sessions form one series per provider and
-- limit_type, ordered by at. A report older than the series' latest row, or equal to the row before it, is dropped.
CREATE TABLE metering_limits (
    id          TEXT PRIMARY KEY NOT NULL,
    provider    TEXT NOT NULL,
    limit_type  TEXT NOT NULL,
    -- 0..1; NULL: not reported.
    utilization REAL,
    -- NULL: not reported.
    resets_at   TEXT,
    status      TEXT NOT NULL DEFAULT '',
    session_id  TEXT,
    seq         INTEGER,
    at          TEXT NOT NULL,
    recorded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq, limit_type)
);
CREATE INDEX metering_limits_time ON metering_limits (provider, limit_type, at);
