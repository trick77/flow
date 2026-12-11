-- set_aside: Flow set the changed run's session aside (the sidebar's Done shelf), so the run is no longer in the main
-- list where the owner would notice it. It counts in unacknowledged until the owner opened the schedule's page, as a
-- target that failed before it had a session does. A target whose session the owner took over is not marked: that
-- session stays in the main list.
ALTER TABLE schedule_run_targets ADD COLUMN set_aside INTEGER NOT NULL DEFAULT 0 CHECK (set_aside IN (0, 1));
