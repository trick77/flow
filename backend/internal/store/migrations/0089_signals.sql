-- Signals: the findings an outside system pushes in (Radar today), one unattended session per affected repository.

-- The inbound's settings: exactly one row. enabled off answers every push 403 and starts nothing. token_hash is the
-- hex sha256 of the bearer token the pusher authenticates with, token_prefix its first characters, to tell tokens
-- apart. mcp_server_id is the MCP server signal sessions load; deleting that server clears the choice.
CREATE TABLE signal_settings (
    id               INTEGER PRIMARY KEY CHECK (id = 1),
    enabled          INTEGER NOT NULL DEFAULT 0 CHECK (enabled IN (0, 1)),
    token_hash       TEXT NOT NULL DEFAULT '',
    token_prefix     TEXT NOT NULL DEFAULT '',
    mcp_server_id    TEXT REFERENCES mcp_servers (id) ON DELETE SET NULL,
    last_delivery_at TEXT
);
INSERT INTO signal_settings (id) VALUES (1);

-- The projects whose signal sessions may release and deploy after the merge. A project with no row runs without that
-- standing word; the settings list every non-scratch project either way. A deleted project takes its row along.
CREATE TABLE signal_projects (
    project_id TEXT PRIMARY KEY NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    ship       INTEGER NOT NULL DEFAULT 0 CHECK (ship IN (0, 1))
);

-- One push, whatever it held: the raw body, kept for the detail page. idempotency_key is the pusher's delivery id;
-- a push with a known key is answered 202 and changes nothing.
CREATE TABLE signal_deliveries (
    id              TEXT PRIMARY KEY NOT NULL,
    idempotency_key TEXT NOT NULL UNIQUE,
    received_at     TEXT NOT NULL,
    payload         TEXT NOT NULL
);

-- One repository's share of the pushes, and the session Flow started for it. status: pending (no session yet),
-- running, then one of the final ones: changed, nothing (what the agent reported), unreported (it ended without a
-- report), failed (the session failed, could not be started or ran too long), unmatched (no project holds the repo,
-- no session was started). reported_outcome and summary are the agent's report; error is a code. project_name and
-- ship are the ones at the start: the row outlives its project and its session. deployed_at is the deploy Flow saw
-- succeed, waited_at when the session was last seen waiting for the owner (the run's time limit counts from it).
-- archive_pending: a nothing target whose session is still to be archived, archive_tries the attempts so far.
-- acknowledged_at: the owner has seen a target that counts for attention.
CREATE TABLE signal_targets (
    id               TEXT PRIMARY KEY NOT NULL,
    repo             TEXT NOT NULL,
    project_id       TEXT REFERENCES projects (id) ON DELETE SET NULL,
    project_name     TEXT NOT NULL DEFAULT '',
    session_id       TEXT REFERENCES sessions (id) ON DELETE SET NULL,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK (status IN ('pending', 'running', 'changed', 'nothing', 'unreported', 'failed', 'unmatched')),
    ship             INTEGER NOT NULL DEFAULT 0 CHECK (ship IN (0, 1)),
    reported_outcome TEXT NOT NULL DEFAULT '' CHECK (reported_outcome IN ('', 'changed', 'nothing')),
    summary          TEXT NOT NULL DEFAULT '',
    error            TEXT NOT NULL DEFAULT '',
    created_at       TEXT NOT NULL,
    started_at       TEXT,
    finished_at      TEXT,
    deployed_at      TEXT,
    waited_at        TEXT,
    duration_ms      INTEGER,
    cost_usd         REAL,
    acknowledged_at  TEXT,
    archive_pending  INTEGER NOT NULL DEFAULT 0 CHECK (archive_pending IN (0, 1)),
    archive_tries    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX signal_targets_session ON signal_targets (session_id) WHERE session_id IS NOT NULL;
CREATE INDEX signal_targets_project ON signal_targets (project_id);
-- The overlap guard: a repo has one running and one pending target at most, so a push that comes while the last run's
-- session still works lands in the pending one, or starts a waiting follow-up.
CREATE UNIQUE INDEX signal_targets_running ON signal_targets (repo) WHERE status = 'running';
CREATE UNIQUE INDEX signal_targets_pending ON signal_targets (repo) WHERE status = 'pending';
CREATE INDEX signal_targets_status ON signal_targets (status) WHERE status IN ('pending', 'running');
CREATE INDEX signal_targets_archive ON signal_targets (id) WHERE archive_pending = 1;

-- One finding, kept with the delivery it came in on and the target it was folded into. The twelve fields of Radar's
-- finding as text; triggers is its JSON array of strings. A push while a target waits folds its findings into that
-- target, so the two references can name different deliveries.
CREATE TABLE signal_findings (
    id          TEXT PRIMARY KEY NOT NULL,
    delivery_id TEXT NOT NULL REFERENCES signal_deliveries (id) ON DELETE CASCADE,
    target_id   TEXT NOT NULL REFERENCES signal_targets (id) ON DELETE CASCADE,
    repo        TEXT NOT NULL DEFAULT '',
    image       TEXT NOT NULL DEFAULT '',
    product_id  TEXT NOT NULL DEFAULT '',
    vuln_id     TEXT NOT NULL DEFAULT '',
    level       TEXT NOT NULL DEFAULT '',
    triggers    TEXT NOT NULL DEFAULT '[]',
    ecosystem   TEXT NOT NULL DEFAULT '',
    package     TEXT NOT NULL DEFAULT '',
    version     TEXT NOT NULL DEFAULT '',
    fixed_in    TEXT NOT NULL DEFAULT '',
    running     TEXT NOT NULL DEFAULT '',
    url         TEXT NOT NULL DEFAULT ''
);
CREATE INDEX signal_findings_target ON signal_findings (target_id);
CREATE INDEX signal_findings_delivery ON signal_findings (delivery_id);

-- The target a signal started the session for; NULL for every other session. No foreign key: the row it names goes
-- with its delivery or its pruned target, and the session then reads as one no signal started.
ALTER TABLE sessions ADD COLUMN signal_target_id TEXT;
CREATE INDEX sessions_signal_target ON sessions (signal_target_id) WHERE signal_target_id IS NOT NULL;
