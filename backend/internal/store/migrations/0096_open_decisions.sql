-- The decision model's reading of the final reply of a turn (internal/decisions): does it leave a decision to the
-- owner. One row per turn.ended (session_id, seq): the follower handing an event on again asks nothing twice.
-- session_id has no key: the rows outlive archived sessions. state: pending (asked, no answer yet), answered, failed
-- (no answer: error_class says why). probability is how sure the model is that the reply does, NULL without an answer
-- or when it refused. input is the text the model read (redacted, cut), kept to check the answers by hand; the
-- observer blanks it 90 days after asked_at.
-- The rows of the three questions no longer asked go, and with them the columns that held a constant or nothing for
-- this one (question, choice, confidence, probabilities, actual, acted_at) or followed from probability (expected).
-- SQLite cannot change a CHECK or a UNIQUE in place: the table is rebuilt. No table references course_decisions.
CREATE TABLE course_decisions_new (
    id INTEGER PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    kind TEXT NOT NULL CHECK (kind IN ('spec', 'build')),
    state TEXT NOT NULL CHECK (state IN ('pending', 'answered', 'failed')),
    input TEXT NOT NULL DEFAULT '',
    error_class TEXT NOT NULL DEFAULT '',
    probability REAL,
    refused INTEGER NOT NULL DEFAULT 0 CHECK (refused IN (0, 1)),
    asked_at TEXT NOT NULL,
    answered_at TEXT,
    UNIQUE (session_id, seq)
);

INSERT INTO course_decisions_new (id, project_id, session_id, seq, kind, state, input, error_class, probability,
    refused, asked_at, answered_at)
SELECT id, project_id, session_id, seq, kind, state, input, error_class, probability, refused, asked_at, answered_at
FROM course_decisions WHERE question = 'open_decision';

DROP TABLE course_decisions;
ALTER TABLE course_decisions_new RENAME TO course_decisions;
CREATE INDEX course_decisions_time ON course_decisions (asked_at);
