-- create_pending: the create that made the row is to send its first message and has not yet. Left set by a create cut off
-- in between: its retry sends the message, and a row nobody retries is removed. Rows from before count as sent.
ALTER TABLE sessions ADD COLUMN create_pending INTEGER NOT NULL DEFAULT 0 CHECK (create_pending IN (0, 1));
