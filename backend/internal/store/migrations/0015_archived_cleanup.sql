-- Sessions archived before archiving dropped their worktrees kept them in the sandbox: marked for the cleanup that
-- runs at each sandbox's next bring-up (sessions.Service.Sweep), which removes them now. Removing an already removed
-- session again is a no-op.
UPDATE sessions SET cleanup_pending = 1 WHERE archived_at IS NOT NULL;
