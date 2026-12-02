-- The owner's sidebar flags on a session. pinned: leads the list. settled_at: when it was set aside, out of the main
-- list but not archived (NULL: not set aside); anything that needs the owner clears it. unsettled_at: when the owner
-- last brought it back or pinned it.
ALTER TABLE sessions ADD COLUMN pinned INTEGER NOT NULL DEFAULT 0 CHECK (pinned IN (0, 1));
ALTER TABLE sessions ADD COLUMN settled_at TEXT;
ALTER TABLE sessions ADD COLUMN unsettled_at TEXT;
-- A project's badge colour; auto: the UI derives one from the project id.
ALTER TABLE projects ADD COLUMN color TEXT NOT NULL DEFAULT 'auto'
    CHECK (color IN ('auto', 'clay', 'amber', 'olive', 'green', 'teal', 'blue', 'purple', 'rose'));
