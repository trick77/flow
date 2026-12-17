-- Sandbox auto-update: the sandbox rebuilds itself when a new base image is published and no session is working
-- (owner_profile.sandbox_auto_update). auto_update_running: a run is under way; auto_update_run_from the agent CLI
-- versions before it (JSON, as sandboxes.harnesses); auto_update_run_created: the run's instance was made from the
-- new image already (a bring-up that failed past its create), so the next warm bring-up reports the update.
-- auto_update_at is the notice of a self-rebuild the owner has not marked seen yet (NULL: none), auto_update_from
-- the versions before it (JSON), kept from the first unseen rebuild so the notice shows the whole jump. The run and
-- the notice columns are written only by targeted store methods, never by sandboxes' whole-row upsert.
ALTER TABLE owner_profile ADD COLUMN sandbox_auto_update INTEGER NOT NULL DEFAULT 1 CHECK (sandbox_auto_update IN (0, 1));
ALTER TABLE sandboxes ADD COLUMN auto_update_running INTEGER NOT NULL DEFAULT 0 CHECK (auto_update_running IN (0, 1));
ALTER TABLE sandboxes ADD COLUMN auto_update_run_from TEXT NOT NULL DEFAULT '';
ALTER TABLE sandboxes ADD COLUMN auto_update_run_created INTEGER NOT NULL DEFAULT 0 CHECK (auto_update_run_created IN (0, 1));
ALTER TABLE sandboxes ADD COLUMN auto_update_at TEXT;
ALTER TABLE sandboxes ADD COLUMN auto_update_from TEXT NOT NULL DEFAULT '';
