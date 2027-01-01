-- A started session (parent_id) gets a final recap pass at its archive like any other; until now its archive closed
-- that pass at once. Those archived without a recap whose log is still there get it now, from the log's start.
UPDATE sessions SET recap_closed = 0, recap_seq = 0
	WHERE parent_id IS NOT NULL AND archived_at IS NOT NULL AND log_dropped = 0 AND recap = '';
