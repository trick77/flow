-- turn_origin: what started the session's open turn: its message's origin (user, parent_session, child_report,
-- peer_session) or provider; '' when no turn is open or it is not known.
ALTER TABLE sessions ADD COLUMN turn_origin TEXT NOT NULL DEFAULT '';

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
CREATE INDEX session_requests_to ON session_requests (to_session, state);
CREATE INDEX session_requests_from ON session_requests (from_session, created_at);
