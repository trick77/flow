-- The sandboxes table loses the columns nothing reads or writes (progress_code, arch, ipv4, started_at) and the
-- state 'deleting', never written; a row in it is recorded failed. SQLite cannot drop a CHECK in place: the table is
-- rebuilt. No table references sandboxes.
CREATE TABLE sandboxes_new (
    id            TEXT PRIMARY KEY NOT NULL,
    instance      TEXT NOT NULL UNIQUE,
    state         TEXT NOT NULL DEFAULT 'none'
                  CHECK (state IN ('none', 'setup', 'warm', 'stopping', 'stopped', 'failed')),
    error_code    TEXT NOT NULL DEFAULT '',
    flowd_version TEXT NOT NULL DEFAULT '',
    flowd_token   BLOB,
    -- The agent CLIs' versions its flowd last reported (JSON object, harness id → version); '' none yet.
    harnesses     TEXT NOT NULL DEFAULT '',
    last_used_at  TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);

INSERT INTO sandboxes_new (id, instance, state, error_code, flowd_version, flowd_token, harnesses, last_used_at,
    created_at, updated_at)
SELECT id, instance, CASE state WHEN 'deleting' THEN 'failed' ELSE state END, error_code, flowd_version,
    flowd_token, harnesses, last_used_at, created_at, updated_at
FROM sandboxes;

DROP TABLE sandboxes;
ALTER TABLE sandboxes_new RENAME TO sandboxes;
