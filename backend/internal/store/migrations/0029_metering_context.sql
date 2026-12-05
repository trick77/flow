-- How full the context window was as the turn ended (turn.ended.context) and the limit it was measured against.
-- Written with the turn, so a later change of a model's limits does not rewrite old turns. NULL when the provider
-- reported none. No CHECK (see 0002).
ALTER TABLE metering_turns ADD COLUMN context_tokens INTEGER;
ALTER TABLE metering_turns ADD COLUMN context_limit INTEGER;
