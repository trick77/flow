-- Where the work of a session without a course stands, as its last work.updated had it (the event's JSON data, ''
-- before any): the sidebar shows it, and it stays after archive, when the log is gone.
ALTER TABLE sessions ADD COLUMN work TEXT NOT NULL DEFAULT '';
