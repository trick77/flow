-- recap_pending_at: since when uncovered finished turns wait for their recap. NULL: nothing pending. A turn ending
-- over uncovered ones keeps the stamp, so a session that never goes quiet still gets its recap.
ALTER TABLE sessions ADD COLUMN recap_pending_at TEXT;

-- A session busy at the upgrade with finished turns waiting would otherwise get no time trigger until its next turn end.
UPDATE sessions SET recap_pending_at = last_activity_at
WHERE archived_at IS NULL AND parent_id IS NULL AND turn_end_seq > recap_seq;
