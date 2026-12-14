-- A spec session runs on Claude only, its plan reviewed by an OpenCode model: one on OpenCode would lose all spec
-- handling and have its plan reviewed by the writer's own model. Such sessions become build sessions, as 0072 made the
-- continued ones.
UPDATE sessions SET kind = 'build', spec_approved_at = NULL WHERE kind = 'spec' AND provider = 'opencode';
-- spec_id names a spec session. Builds started from a session that is no spec any more (0072, above) would be archived
-- along with it as its group: they lose the link. from_spec stays: they were started from a spec.
UPDATE sessions SET spec_id = NULL
WHERE spec_id IS NOT NULL AND NOT EXISTS (SELECT 1 FROM sessions s WHERE s.id = sessions.spec_id AND s.kind = 'spec');
