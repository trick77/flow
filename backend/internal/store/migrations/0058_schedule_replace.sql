-- A run that ends with a session the owner is shown replaces the sessions its schedule left in the same project
-- before: those are archived, so a daily schedule does not pile them up.

-- replacement: '' for a target no later run has looked at, pending while its session is still to be archived for a
-- later run's, done once that is settled (archived, kept for a reason, or given up; archive_tries counts the tries
-- as for a nothing target). A target is looked at once.
ALTER TABLE schedule_run_targets ADD COLUMN replacement TEXT NOT NULL DEFAULT ''
    CHECK (replacement IN ('', 'pending', 'done'));
CREATE INDEX schedule_run_targets_replacement ON schedule_run_targets (id) WHERE replacement = 'pending';

-- owner_wrote: the owner sent the session a message other than the one it was created with (origin user), written
-- as the message is sent and as the follower mirrors it. Such a session is the owner's to put away. Nothing stored tells it of
-- a schedule's session from before the column, so those count as written in: none of them is archived unasked.
ALTER TABLE sessions ADD COLUMN owner_wrote INTEGER NOT NULL DEFAULT 0 CHECK (owner_wrote IN (0, 1));
UPDATE sessions SET owner_wrote = 1 WHERE schedule_target_id IS NOT NULL;
