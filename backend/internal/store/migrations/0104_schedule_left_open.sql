-- left_open: the decision model read in the agent's sentence that something the run was to do stayed undone. Runs from
-- before are not read again.
ALTER TABLE schedule_run_targets ADD COLUMN left_open INTEGER NOT NULL DEFAULT 0 CHECK (left_open IN (0, 1));
