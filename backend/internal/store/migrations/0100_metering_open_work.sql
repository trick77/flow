-- One row per entry of a running turn's turn.work events, for an estimate of what the turn cost so far. Not part of the
-- ledger that outlives a session: the session's next turn.ended deletes its rows, as does the session's deletion.
CREATE TABLE metering_open_work (
    id                    TEXT PRIMARY KEY NOT NULL,
    session_id            TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    project_id            TEXT NOT NULL,
    parent_session_id     TEXT,
    -- The turn.work event's position in the session's log.
    seq                   INTEGER NOT NULL,
    -- The entry's place in the event's work, from 0.
    idx                   INTEGER NOT NULL,
    turn                  TEXT NOT NULL,
    -- When the call's first frame arrived (an added-up entry: its first call's).
    at                    TEXT NOT NULL,
    model                 TEXT NOT NULL,
    -- The top-level tool call the work ran under; empty for the main thread's own call.
    parent_tool           TEXT NOT NULL DEFAULT '',
    input_tokens          INTEGER NOT NULL DEFAULT 0,
    output_tokens         INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens     INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens    INTEGER NOT NULL DEFAULT 0,
    -- The part of cache_write_tokens written to the 1-hour cache.
    cache_write_1h_tokens INTEGER NOT NULL DEFAULT 0,
    recorded_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq, idx)
);
-- Read by the session that started this one, as metering_turn_work is.
CREATE INDEX metering_open_work_parent ON metering_open_work (parent_session_id);
