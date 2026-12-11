-- A schedule's session is titled with the schedule's name and follows it when the name changes, until the owner
-- renames the session. Such a title was stored as the owner's (title_source 'owner'), as a rename is. It now is
-- 'parent', the title given by what started the session, which for a session with a schedule_target_id is the
-- schedule: no new value, which would need the sessions table rebuilt for its CHECK (see 0037). The sessions whose
-- title still equals their schedule's name move over; one that differs was renamed, or its schedule was, and stays
-- the owner's.
UPDATE sessions SET title_source = 'parent'
WHERE title_source = 'owner' AND schedule_target_id IS NOT NULL
  AND title = (SELECT s.name FROM schedule_run_targets t JOIN schedules s ON s.id = t.schedule_id
               WHERE t.id = sessions.schedule_target_id);
