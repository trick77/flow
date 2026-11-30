-- The session's role, set at creation. standard: a session on one model. orchestrator: a session that plans and
-- reviews and hands search and implementation to subagents of a fixed composition; every session before this one is
-- standard.
ALTER TABLE sessions ADD COLUMN role TEXT NOT NULL DEFAULT 'standard' CHECK (role IN ('standard', 'orchestrator'));
