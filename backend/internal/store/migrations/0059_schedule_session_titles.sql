-- A schedule's session is titled with the schedule's name and follows it when the name changes, until the owner
-- renames the session. Such a title was stored as the owner's (title_source 'owner'), as a rename is. It now is
-- 'parent', the title given by what started the session, which for a session with a schedule_target_id is the
-- schedule: no new value, which would need the sessions table rebuilt for its CHECK (see 0037). The sessions whose
-- title still equals their schedule's name move over; one that differs was renamed, or its schedule was, and stays
-- the owner's.
--
-- A title is cut to 80 bytes, a name may be 80 characters: the title of a longer name is the name cut on a rune,
-- with no space left at the cut. So for such a name the title is the name's beginning and ends at the cap: at 76
-- bytes or more, a rune of 4 bytes that no longer fit and one space taken off. A shorter beginning is a rename.
UPDATE sessions SET title_source = 'parent'
WHERE title_source = 'owner' AND schedule_target_id IS NOT NULL
  AND EXISTS (SELECT 1 FROM schedule_run_targets t JOIN schedules s ON s.id = t.schedule_id
              WHERE t.id = sessions.schedule_target_id
                AND (sessions.title = s.name
                     OR length(CAST(s.name AS BLOB)) > 80
                        AND length(CAST(sessions.title AS BLOB)) BETWEEN 76 AND 80
                        AND substr(s.name, 1, length(sessions.title)) = sessions.title));
