-- status_seq: seq of the session.status event that last changed the status (0: none since this column exists). The
-- turn-end seq cannot stand in: a session waiting for the owner is still inside its turn.
ALTER TABLE sessions ADD COLUMN status_seq INTEGER NOT NULL DEFAULT 0;
-- reported_seq: the status_seq last told the session that started this one, by a report or by a wait's answer;
-- status_seq above it is a status the parent has not been told yet.
ALTER TABLE sessions ADD COLUMN reported_seq INTEGER NOT NULL DEFAULT 0;
