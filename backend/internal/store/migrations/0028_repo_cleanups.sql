-- A removed repository's checkout still in the sandbox (docs/architecture.md, "Owner operations on projects"): written
-- in the removal's transaction, removed once flowd's repo cleanup job reports done. No foreign key: the repository row
-- is gone, and the project's may go too (a missing checkout counts as removed). repo is owner/name; session_ids a JSON
-- array of the archived sessions deleted with it; attempt names the next job (layout.RepoCleanupJobID), since a job id
-- with a result never runs again.
CREATE TABLE repo_cleanups (
    id          TEXT PRIMARY KEY NOT NULL,
    project_dir TEXT NOT NULL,
    repo        TEXT NOT NULL,
    session_ids TEXT NOT NULL DEFAULT '[]',
    attempt     INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
