-- An orchestrator session's stamps as its last course.updated had them (the event's JSON data, '' before any): the
-- sidebar shows them, and they stay after archive, when the log is gone. A project's merge guard is on unless the
-- owner turns it off.
ALTER TABLE sessions ADD COLUMN course TEXT NOT NULL DEFAULT '';
ALTER TABLE projects ADD COLUMN merge_guard INTEGER NOT NULL DEFAULT 1;
