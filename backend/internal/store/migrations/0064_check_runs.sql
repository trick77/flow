-- ship's gate runs in a project's sessions (check.ran), kept to list the tests that were red in one run and green in
-- another: the project's flaky tests. One row per run, unique by the event (session_id, seq): the follower handing an
-- event on again adds nothing. session_id has no key: a project's history outlives its archived sessions. dirty: the
-- work tree differed from head, so the run checked more than head. steps is
-- the run's steps as JSON ([{"name","status"}]). A deleted project takes its runs along; only the newest runs per
-- project are kept (checks.KeepRuns).
CREATE TABLE check_runs (
    id INTEGER PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    session_id TEXT NOT NULL,
    seq INTEGER NOT NULL,
    repo TEXT NOT NULL,
    head TEXT NOT NULL,
    dirty INTEGER NOT NULL DEFAULT 0 CHECK (dirty IN (0, 1)),
    started_at TEXT NOT NULL,
    ended_at TEXT NOT NULL,
    result TEXT NOT NULL CHECK (result IN ('pass', 'fail')),
    steps TEXT NOT NULL,
    UNIQUE (session_id, seq)
);

CREATE INDEX check_runs_project ON check_runs (project_id, started_at);

-- The tests a run saw fail. name '' is a package or test file that failed without a test named.
CREATE TABLE check_failures (
    run_id INTEGER NOT NULL REFERENCES check_runs (id) ON DELETE CASCADE,
    step TEXT NOT NULL,
    scope TEXT NOT NULL,
    name TEXT NOT NULL,
    PRIMARY KEY (run_id, step, scope, name)
);
