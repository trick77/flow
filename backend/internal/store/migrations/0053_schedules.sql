-- Schedules: the server starts sessions unattended, one per project of the schedule at each slot.

-- cron_template is what the helper model read out of interval_text ("~" and "a~b" are slots still to draw), cron the
-- draw that runs, on the wall clock of time_zone. next_run_at is NULL while disabled, and for a cron with no run
-- left. disabled_reason is '' when the owner paused it, else why Flow did. failures counts the consecutive runs in
-- which every target failed. provider, model, effort, claude_auth and mode are a session's, checked where a session
-- is created.
CREATE TABLE schedules (
    id              TEXT PRIMARY KEY NOT NULL,
    name            TEXT NOT NULL,
    prompt          TEXT NOT NULL,
    provider        TEXT NOT NULL,
    model           TEXT NOT NULL,
    effort          TEXT NOT NULL DEFAULT 'default',
    claude_auth     TEXT NOT NULL DEFAULT '',
    mode            TEXT NOT NULL DEFAULT 'auto',
    interval_text   TEXT NOT NULL,
    cron_template   TEXT NOT NULL,
    cron            TEXT NOT NULL,
    time_zone       TEXT NOT NULL,
    enabled         INTEGER NOT NULL DEFAULT 1 CHECK (enabled IN (0, 1)),
    disabled_reason TEXT NOT NULL DEFAULT '' CHECK (disabled_reason IN ('', 'failures', 'no_projects')),
    disabled_at     TEXT,
    next_run_at     TEXT,
    failures        INTEGER NOT NULL DEFAULT 0,
    created_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at      TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
-- Serves only a query that says enabled = 1 itself.
CREATE INDEX schedules_due ON schedules (next_run_at) WHERE enabled = 1;

-- The projects a schedule runs in, in the owner's order. A deleted project takes its row along; a schedule left
-- with none is disabled by the worker (no_projects).
CREATE TABLE schedule_projects (
    schedule_id TEXT NOT NULL REFERENCES schedules (id) ON DELETE CASCADE,
    project_id  TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    position    INTEGER NOT NULL DEFAULT 0,
    PRIMARY KEY (schedule_id, project_id)
);
CREATE INDEX schedule_projects_project ON schedule_projects (project_id);

-- One row per slot that started anything, or per run the owner asked for (manual). finished_at is NULL while one of
-- its targets is open.
CREATE TABLE schedule_runs (
    id          TEXT PRIMARY KEY NOT NULL,
    schedule_id TEXT NOT NULL REFERENCES schedules (id) ON DELETE CASCADE,
    slot_at     TEXT NOT NULL,
    manual      INTEGER NOT NULL DEFAULT 0 CHECK (manual IN (0, 1)),
    started_at  TEXT NOT NULL,
    finished_at TEXT
);
CREATE INDEX schedule_runs_schedule ON schedule_runs (schedule_id, started_at);
CREATE INDEX schedule_runs_unfinished ON schedule_runs (started_at) WHERE finished_at IS NULL;

-- One project of a run, and the session started for it. status: pending (no session yet), running, then one of the
-- final ones: changed, nothing (what the agent reported), unreported (it ended without a report), failed.
-- reported_outcome and summary are the agent's last report, kept while running; error is a code. project_name is the
-- name at the run's start: the row outlives its project and its session. archive_pending: a nothing target whose
-- session is still to be archived, archive_tries the attempts so far. acknowledged_at: the owner has seen a target
-- that failed before it had a session.
CREATE TABLE schedule_run_targets (
    id               TEXT PRIMARY KEY NOT NULL,
    run_id           TEXT NOT NULL REFERENCES schedule_runs (id) ON DELETE CASCADE,
    schedule_id      TEXT NOT NULL REFERENCES schedules (id) ON DELETE CASCADE,
    project_id       TEXT REFERENCES projects (id) ON DELETE SET NULL,
    project_name     TEXT NOT NULL,
    session_id       TEXT REFERENCES sessions (id) ON DELETE SET NULL,
    status           TEXT NOT NULL DEFAULT 'pending'
                     CHECK (status IN ('pending', 'running', 'changed', 'nothing', 'unreported', 'failed')),
    reported_outcome TEXT NOT NULL DEFAULT '' CHECK (reported_outcome IN ('', 'changed', 'nothing')),
    summary          TEXT NOT NULL DEFAULT '',
    error            TEXT NOT NULL DEFAULT '',
    started_at       TEXT,
    finished_at      TEXT,
    duration_ms      INTEGER,
    cost_usd         REAL,
    archive_pending  INTEGER NOT NULL DEFAULT 0 CHECK (archive_pending IN (0, 1)),
    archive_tries    INTEGER NOT NULL DEFAULT 0,
    acknowledged_at  TEXT
);
CREATE INDEX schedule_run_targets_run ON schedule_run_targets (run_id);
CREATE INDEX schedule_run_targets_schedule ON schedule_run_targets (schedule_id, status);
CREATE INDEX schedule_run_targets_project ON schedule_run_targets (project_id);
CREATE INDEX schedule_run_targets_session ON schedule_run_targets (session_id) WHERE session_id IS NOT NULL;
-- The overlap guard: a project of a schedule has one open target at most, so a slot that comes while the last run's
-- session still works leaves that project out.
CREATE UNIQUE INDEX schedule_run_targets_open ON schedule_run_targets (schedule_id, project_id)
    WHERE status IN ('pending', 'running');
CREATE INDEX schedule_run_targets_status ON schedule_run_targets (status) WHERE status IN ('pending', 'running');
CREATE INDEX schedule_run_targets_archive ON schedule_run_targets (id) WHERE archive_pending = 1;

-- The target a schedule started the session for; NULL for every other session. No foreign key: the row it names
-- goes with its schedule or its pruned run, and the session then reads as one no schedule started.
ALTER TABLE sessions ADD COLUMN schedule_target_id TEXT;
CREATE INDEX sessions_schedule_target ON sessions (schedule_target_id) WHERE schedule_target_id IS NOT NULL;
