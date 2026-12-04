-- Setup scripts run per repository (docs/architecture.md, "Setup scripts"). setup_hash is the git blob of the
-- .flow/setup.sh last taken up ('' none, or the checkout failed), setup_attempt the counter a retry increments; both
-- name the job (layout.SetupJobID). setup_status: '' not run (or no script), running, done, failed. A failed one
-- blocks the project's sessions until the hash changes or the owner retries.
ALTER TABLE project_repos ADD COLUMN setup_hash TEXT NOT NULL DEFAULT '';
ALTER TABLE project_repos ADD COLUMN setup_attempt INTEGER NOT NULL DEFAULT 0;
ALTER TABLE project_repos ADD COLUMN setup_status TEXT NOT NULL DEFAULT ''
    CHECK (setup_status IN ('', 'running', 'done', 'failed'));
