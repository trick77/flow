-- The question a chat's run waits for: its message id until its message.user is on file, then "". A turn end may
-- close the run only once that question is on file — the host logs a turn a crash left open lost at its next start,
-- which is the next question's, and that end is history — and the row keeps the tie across a restart, so a follower
-- a server restart starts waits for the same question one the ask started would.
ALTER TABLE chats ADD COLUMN waiting_msg TEXT NOT NULL DEFAULT '';
