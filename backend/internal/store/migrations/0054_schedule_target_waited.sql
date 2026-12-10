-- waited_at: when the schedule worker last saw the target's session wait for the owner (approval, question, plan);
-- NULL for one never seen waiting. How long a target may run (BACKEND_SCHEDULE_RUN_MAX) counts from there, not from
-- started_at: a session the owner answered after hours has that time to go on, and the session's own row forgets
-- that it waited with its next status.
ALTER TABLE schedule_run_targets ADD COLUMN waited_at TEXT;
