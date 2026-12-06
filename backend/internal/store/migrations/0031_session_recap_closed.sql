-- recap_closed = 1: the archived session's final recap pass is done, or it was archived before this column existed
-- with nothing left to recap. Archiving sets it to 0, which opens that pass; a live session's value means nothing.
ALTER TABLE sessions ADD COLUMN recap_closed INTEGER NOT NULL DEFAULT 0;

-- Sessions archived before with nothing left due are deliberately not recapped again; one archived while its turns
-- were still due (waiting for a warm sandbox) keeps its final pass.
UPDATE sessions SET recap_closed = 1 WHERE archived_at IS NOT NULL AND turn_end_seq <= recap_seq;
