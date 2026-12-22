-- Claude models are Claude Code's family aliases (owner's rule: always the newest release, no version pinned): every
-- stored release id becomes its family's alias, so a session, schedule or default runs on the newest release from its
-- next start. The metering tables keep the release that ran.
UPDATE sessions SET model = 'fable' WHERE model LIKE 'claude-fable-%';
UPDATE sessions SET model = 'opus' WHERE model LIKE 'claude-opus-%';
UPDATE sessions SET model = 'sonnet' WHERE model LIKE 'claude-sonnet-%';
UPDATE sessions SET model = 'haiku' WHERE model LIKE 'claude-haiku-%';
UPDATE schedules SET model = 'fable' WHERE model LIKE 'claude-fable-%';
UPDATE schedules SET model = 'opus' WHERE model LIKE 'claude-opus-%';
UPDATE schedules SET model = 'sonnet' WHERE model LIKE 'claude-sonnet-%';
UPDATE schedules SET model = 'haiku' WHERE model LIKE 'claude-haiku-%';
UPDATE session_pending_settings SET model = 'fable' WHERE model LIKE 'claude-fable-%';
UPDATE session_pending_settings SET model = 'opus' WHERE model LIKE 'claude-opus-%';
UPDATE session_pending_settings SET model = 'sonnet' WHERE model LIKE 'claude-sonnet-%';
UPDATE session_pending_settings SET model = 'haiku' WHERE model LIKE 'claude-haiku-%';
UPDATE owner_profile SET default_model = 'fable' WHERE default_model LIKE 'claude-fable-%';
UPDATE owner_profile SET default_model = 'opus' WHERE default_model LIKE 'claude-opus-%';
UPDATE owner_profile SET default_model = 'sonnet' WHERE default_model LIKE 'claude-sonnet-%';
UPDATE owner_profile SET default_model = 'haiku' WHERE default_model LIKE 'claude-haiku-%';
UPDATE projects SET default_model = 'fable' WHERE default_model LIKE 'claude-fable-%';
UPDATE projects SET default_model = 'opus' WHERE default_model LIKE 'claude-opus-%';
UPDATE projects SET default_model = 'sonnet' WHERE default_model LIKE 'claude-sonnet-%';
UPDATE projects SET default_model = 'haiku' WHERE default_model LIKE 'claude-haiku-%';
