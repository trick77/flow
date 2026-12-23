-- When the owner last took a session back from where it was set aside (Reopen, an Undo, a pin): the sidebar leaves it in
-- sight until it has worked again. unsettled_at does not tell: looking at an unseen session stamps it too.
ALTER TABLE sessions ADD COLUMN reopened_at TEXT;
