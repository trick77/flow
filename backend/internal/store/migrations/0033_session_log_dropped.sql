-- log_dropped = 1: the archived session's log directory in the sandbox is removed (or was not there); a live
-- session's value means nothing. Rows archived before are due by the same rule as new ones.
ALTER TABLE sessions ADD COLUMN log_dropped INTEGER NOT NULL DEFAULT 0;
