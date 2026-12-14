-- revision_of: the build session a revision spec session revises the spec of. One link to the build, not to the spec
-- it starts from: what is asked of it later is "which specs belong to this build" and "which build is this spec's";
-- the original spec is the build's spec_id. SET NULL like spec_id: a deleted build leaves an orphaned revision, never
-- a refused delete. revision_sent_at: when the revision's approved plan went to that build as a message (NULL: not
-- yet); from then on the revision is built, and frozen like its spec.
ALTER TABLE sessions ADD COLUMN revision_of TEXT REFERENCES sessions (id) ON DELETE SET NULL;
ALTER TABLE sessions ADD COLUMN revision_sent_at TEXT;
CREATE INDEX sessions_revision ON sessions (revision_of);
