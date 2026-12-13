-- spec_id: the approved spec session a build session was started from. SET NULL like parent_id and works_in: deleting
-- the spec (its project's archived sessions, a failed create's undo) must neither take the build session along nor be
-- refused for it; the build session already holds the plan in its first message. spec_continued_at: when the owner
-- continued a spec session itself into building (NULL: not continued, or a build session).
ALTER TABLE sessions ADD COLUMN spec_id TEXT REFERENCES sessions (id) ON DELETE SET NULL;
ALTER TABLE sessions ADD COLUMN spec_continued_at TEXT;
CREATE INDEX sessions_spec ON sessions (spec_id);
