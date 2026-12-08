-- A session's usage is read by session and by the session that started it; the tables' UNIQUE (session_id, seq, ...)
-- serves the other reads by session.
CREATE INDEX metering_turns_parent ON metering_turns (parent_session_id);
CREATE INDEX metering_turn_models_parent ON metering_turn_models (parent_session_id);
CREATE INDEX metering_helper_calls_session ON metering_helper_calls (session_id);
