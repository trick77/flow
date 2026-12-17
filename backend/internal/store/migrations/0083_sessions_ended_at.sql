-- ended_at: a started session (parent_id) that is over for good. Its host is stopped and never starts again; the row
-- stays listed under the session that started it until the owner archives that one. Only the owner archives, and only
-- a main session, which takes its children along.
ALTER TABLE sessions ADD COLUMN ended_at TEXT;

-- The children Flow and their orchestrators archived while the session that started them is live come back as ended.
-- One with its cleanup still pending or its log gone stays archived: there is work left to do, or nothing to show.
UPDATE sessions SET ended_at = archived_at, archived_at = NULL, waiting_for = '', background_tasks = 0,
	turn_started_at = NULL,
	turn_interrupted = CASE WHEN status IN ('working', 'queued', 'approval', 'question', 'plan') THEN 1 ELSE turn_interrupted END,
	reported_seq = max(reported_seq, status_seq),
	status = CASE WHEN status IN ('working', 'queued', 'approval', 'question', 'plan') THEN 'done' ELSE status END
	WHERE parent_id IS NOT NULL AND archived_at IS NOT NULL AND cleanup_pending = 0 AND log_dropped = 0
		AND EXISTS (SELECT 1 FROM sessions p WHERE p.id = sessions.parent_id AND p.archived_at IS NULL);
