-- composition: the id of the fixed composition an orchestrator session was created with, '' for a standard session.
-- Every orchestrator before this column runs the one composition there was.
ALTER TABLE sessions ADD COLUMN composition TEXT NOT NULL DEFAULT '';
UPDATE sessions SET composition = 'orchestrated' WHERE role = 'orchestrator';
-- works_in: the session in whose worktrees this one works (a composition's implementer session); it has no worktrees
-- of its own. NULL: a session with its own worktrees.
ALTER TABLE sessions ADD COLUMN works_in TEXT REFERENCES sessions (id) ON DELETE SET NULL;
CREATE INDEX sessions_works_in ON sessions (works_in);
-- turn_interrupted: the last turn ended interrupted, and no turn started since.
ALTER TABLE sessions ADD COLUMN turn_interrupted INTEGER NOT NULL DEFAULT 0;
