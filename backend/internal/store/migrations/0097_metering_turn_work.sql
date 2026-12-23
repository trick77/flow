-- One row per entry of turn.ended.work: a model call of the main thread, or all calls under one top-level tool call
-- (a subagent) on one model added up. It exists to split a turn's reported cost over time and subagents: the cost
-- itself stays in metering_turns and metering_turn_models, and these rows may be incomplete.
CREATE TABLE metering_turn_work (
    id                    TEXT PRIMARY KEY NOT NULL,
    session_id            TEXT NOT NULL,
    project_id            TEXT NOT NULL,
    parent_session_id     TEXT,
    -- The turn.ended event's position in the session's log.
    seq                   INTEGER NOT NULL,
    -- The entry's place in work, from 0.
    idx                   INTEGER NOT NULL,
    turn                  TEXT NOT NULL DEFAULT '',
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
    -- Above 0: a task whose model calls the stream did not carry, and how long it ran. Its tokens are 0.
    unseen_ms             INTEGER NOT NULL DEFAULT 0,
    ended_at              TEXT NOT NULL,
    recorded_at           TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq, idx)
);
-- Read by the session that started this one, as metering_turn_models is.
CREATE INDEX metering_turn_work_parent ON metering_turn_work (parent_session_id);
