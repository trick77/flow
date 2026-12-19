-- The messages waiting in a session's queue, as a JSON array of their ids: the sidebar's count. The ids, not a number:
-- a message is logged queued again under its id when it moves in the queue, and a number would count it twice. NULL:
-- not known (a session from before this column), read from the log at its next queue event.
ALTER TABLE sessions ADD COLUMN queued_ids TEXT;
