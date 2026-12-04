-- A deleted project's work still in the sandbox (docs/architecture.md, "Owner operations on projects"): written in the
-- delete's transaction, removed once flowd's cleanup job reports done. No foreign key: the project row is gone.
-- session_ids is a JSON array of every session id the project had; attempt names the next job (layout.CleanupJobID),
-- since a job id with a result never runs again.
CREATE TABLE project_cleanups (
    project_dir TEXT PRIMARY KEY NOT NULL,
    session_ids TEXT NOT NULL DEFAULT '[]',
    attempt     INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
