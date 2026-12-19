-- A worktree's pull request was never written: a session's pull requests are metering_pull_requests.
ALTER TABLE session_worktrees DROP COLUMN pr_number;
ALTER TABLE session_worktrees DROP COLUMN pr_url;
ALTER TABLE session_worktrees DROP COLUMN pr_title;
ALTER TABLE session_worktrees DROP COLUMN pr_state;
ALTER TABLE session_worktrees DROP COLUMN pr_order;
ALTER TABLE session_worktrees DROP COLUMN pr_note;
