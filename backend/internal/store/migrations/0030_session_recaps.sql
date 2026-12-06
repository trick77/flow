-- A session's recap. recap is the consolidated text derived from all its entries ('' = none yet), recap_seq the log
-- seq up to which the session is recapped, recap_at when recap was last written. turn_end_seq is the seq of the last
-- mirrored turn.ended (0 = none since this column exists). A session is due when turn_end_seq > recap_seq.
ALTER TABLE sessions ADD COLUMN recap TEXT NOT NULL DEFAULT '';
ALTER TABLE sessions ADD COLUMN recap_seq INTEGER NOT NULL DEFAULT 0;
ALTER TABLE sessions ADD COLUMN recap_at TEXT;
ALTER TABLE sessions ADD COLUMN turn_end_seq INTEGER NOT NULL DEFAULT 0;

-- One stage of a session covering the log seqs from_seq through to_seq, written once and never rewritten.
CREATE TABLE session_recap_entries (
    id         INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    from_seq   INTEGER NOT NULL,
    to_seq     INTEGER NOT NULL,
    text       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE INDEX session_recap_entries_session ON session_recap_entries (session_id, to_seq);
