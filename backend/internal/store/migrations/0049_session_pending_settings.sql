-- Model, effort or mode changes made while the session's host is down: kept here, not sent by starting a host for
-- them. One row per change, never merged: a change the host already logged must not carry its fields into a later
-- one. The next host start takes them in seq order (SessionSpec.Settings) and logs each under its cmd_id; Flow drops a
-- row once the host took its command. "" keeps a field.
CREATE TABLE session_pending_settings (
    seq        INTEGER PRIMARY KEY,
    session_id TEXT NOT NULL REFERENCES sessions (id) ON DELETE CASCADE,
    cmd_id     TEXT NOT NULL,
    model      TEXT NOT NULL DEFAULT '',
    effort     TEXT NOT NULL DEFAULT '',
    mode       TEXT NOT NULL DEFAULT ''
);
CREATE INDEX session_pending_settings_session ON session_pending_settings (session_id, seq);
