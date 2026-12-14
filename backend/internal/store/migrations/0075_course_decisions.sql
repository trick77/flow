-- The decision model's reading of the course's free text (internal/decisions), the shadow phase: per transition the
-- question asked, the answer, the transition Flow would have taken (expected) and what the agent did (actual), to
-- calibrate thresholds before Flow steers. One row per question and event (session_id, seq, question): the follower
-- handing an event on again asks nothing twice. session_id has no key: the pairs outlive archived sessions. state:
-- pending (asked, no answer yet), answered, failed (no answer: error_class says why). probabilities is the choice's
-- per value as JSON ({} for a predicate). actual '' until seen; a server restart between ask and act leaves it ''.
-- input is the text the model read (redacted, cut), kept to label and check the pairs by hand; the observer blanks it
-- 90 days after asked_at, so session text does not outlive the calibration it serves.
CREATE TABLE course_decisions (
    id INTEGER PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    question TEXT NOT NULL CHECK (question IN ('mock_review_reply', 'unit_report', 'scope_change', 'open_decision')),
    kind TEXT NOT NULL CHECK (kind IN ('spec', 'build')),
    state TEXT NOT NULL CHECK (state IN ('pending', 'answered', 'failed')),
    input TEXT NOT NULL DEFAULT '',
    error_class TEXT NOT NULL DEFAULT '',
    choice TEXT NOT NULL DEFAULT '',
    confidence REAL,
    probability REAL,
    probabilities TEXT NOT NULL DEFAULT '{}',
    refused INTEGER NOT NULL DEFAULT 0 CHECK (refused IN (0, 1)),
    expected TEXT NOT NULL DEFAULT '',
    actual TEXT NOT NULL DEFAULT '',
    asked_at TEXT NOT NULL,
    answered_at TEXT,
    acted_at TEXT,
    UNIQUE (session_id, seq, question)
);

CREATE INDEX course_decisions_time ON course_decisions (asked_at);
