-- kind: build (a session that may change code) or spec (one that only writes a checked plan, on one model, capped at
-- plan), fixed at creation; every session before this column builds. A column of its own, not a role: role's CHECK
-- cannot be altered in place. spec_approved_at: when the owner approved a spec session's plan (NULL: not yet, or a
-- build session).
ALTER TABLE sessions ADD COLUMN kind TEXT NOT NULL DEFAULT 'build' CHECK (kind IN ('build', 'spec'));
ALTER TABLE sessions ADD COLUMN spec_approved_at TEXT;
