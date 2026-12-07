-- background_tasks: the last session.background count, the session's background tasks that run now; 0 when none or
-- unknown (a stopped sandbox ends them all).
ALTER TABLE sessions ADD COLUMN background_tasks INTEGER NOT NULL DEFAULT 0;
