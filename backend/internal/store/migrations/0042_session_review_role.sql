-- review_role: what a session an orchestrator started reviews as, in the orchestrator's worktrees (works_in); '' for every
-- other session.
ALTER TABLE sessions ADD COLUMN review_role TEXT NOT NULL DEFAULT ''
  CHECK (review_role IN ('', 'plan-reviewer', 'reviewer'));
