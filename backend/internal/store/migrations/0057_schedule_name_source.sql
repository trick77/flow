-- name_source: who wrote a schedule's name. owner: typed by the owner; prompt: the prompt's first line; helper: the
-- helper model, from the prompt. '' is a schedule from before the column: its name is not rewritten, and the next
-- edit decides by comparing it with the prompt's first line.
ALTER TABLE schedules ADD COLUMN name_source TEXT NOT NULL DEFAULT ''
    CHECK (name_source IN ('', 'owner', 'prompt', 'helper'));
