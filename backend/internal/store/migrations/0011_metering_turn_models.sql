-- One row per model that worked in a turn, from turn.ended.models: a turn whose subagents ran on another model has
-- several. The turn's own totals stay in metering_turns and need not equal the sum of these rows: a provider may
-- count calls in one that it leaves out of the other. Entries of the same model in one event are summed into one row.
CREATE TABLE metering_turn_models (
    id                 TEXT PRIMARY KEY NOT NULL,
    session_id         TEXT NOT NULL,
    project_id         TEXT NOT NULL,
    parent_session_id  TEXT,
    -- The turn.ended event's position in the session's log.
    seq                INTEGER NOT NULL,
    turn               TEXT NOT NULL DEFAULT '',
    provider           TEXT NOT NULL,
    model              TEXT NOT NULL,
    -- subscription_token, subscription_login, api_key (Claude) or provider_key (OpenCode).
    credential_mode    TEXT NOT NULL DEFAULT '',
    input_tokens       INTEGER NOT NULL DEFAULT 0,
    output_tokens      INTEGER NOT NULL DEFAULT 0,
    cache_read_tokens  INTEGER NOT NULL DEFAULT 0,
    cache_write_tokens INTEGER NOT NULL DEFAULT 0,
    -- This model's share of the turn's cost as the provider reports it; NULL when it reported none.
    cost_usd           REAL,
    -- Subscription turns only: this model at API prices, when the provider reports one.
    api_equivalent_usd REAL,
    ended_at           TEXT NOT NULL,
    recorded_at        TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq, model)
);
CREATE INDEX metering_turn_models_time ON metering_turn_models (ended_at);
