-- last_text: the last assistant text of the session's last turn (or of the open turn when it stopped to wait for the
-- owner), shortened; what a session that started this one is told.
ALTER TABLE sessions ADD COLUMN last_text TEXT NOT NULL DEFAULT '';
