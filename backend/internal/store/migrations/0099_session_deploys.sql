-- The deploy runs a signal session's own deploy requests started: only such a run marks the signal deployed. Kept here
-- because Flow deploying itself restarts under the very call. server is the deploy server's id; the rowid is the order
-- they were started in.
CREATE TABLE session_deploys (
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    run_id     TEXT NOT NULL,
    server     TEXT NOT NULL,
    project    TEXT NOT NULL,
    service    TEXT NOT NULL,
    version    TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    PRIMARY KEY (session_id, run_id)
);
