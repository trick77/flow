-- Usage across sessions reads the ledger by time window: turns by when they ended, helper calls by when they started.
CREATE INDEX metering_turns_ended ON metering_turns (ended_at);
CREATE INDEX metering_helper_calls_time ON metering_helper_calls (started_at);
