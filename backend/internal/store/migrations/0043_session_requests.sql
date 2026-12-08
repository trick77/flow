-- A message one session sent another it did not start, and the reply owed for it. id is the message id. state: sent
-- (queued or on its way), started (its turn runs), answered (reply stored, not yet delivered), delivered. outcome:
-- done or failed, set with answered.
CREATE TABLE session_requests (
    id           TEXT PRIMARY KEY NOT NULL,
    from_session TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    to_session   TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    state        TEXT NOT NULL DEFAULT 'sent',
    outcome      TEXT NOT NULL DEFAULT '',
    reply        TEXT NOT NULL DEFAULT '',
    created_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at   TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
-- The two partial indexes serve only a query that says state <> 'delivered' itself.
CREATE INDEX session_requests_open ON session_requests (state, updated_at) WHERE state <> 'delivered';
CREATE INDEX session_requests_to_open ON session_requests (to_session, state) WHERE state <> 'delivered';
CREATE INDEX session_requests_from ON session_requests (from_session, created_at);
