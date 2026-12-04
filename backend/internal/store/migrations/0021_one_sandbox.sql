-- One sandbox for all projects (docs/architecture.md, "Sandbox lifecycle"). The per-project rows move aside as
-- legacy_sandboxes: the later migration step reads their instances, tokens and addresses, then drops the table. The
-- new table starts empty; the next bring-up makes its one row.
ALTER TABLE sandboxes RENAME TO legacy_sandboxes;
DROP INDEX sandboxes_ipv4;

CREATE TABLE sandboxes (
    id            TEXT PRIMARY KEY NOT NULL,
    instance      TEXT NOT NULL UNIQUE,
    state         TEXT NOT NULL DEFAULT 'none'
                  CHECK (state IN ('none', 'setup', 'warm', 'stopping', 'stopped', 'failed', 'deleting')),
    progress_code TEXT NOT NULL DEFAULT '',
    error_code    TEXT NOT NULL DEFAULT '',
    arch          TEXT NOT NULL DEFAULT '',
    flowd_version TEXT NOT NULL DEFAULT '',
    flowd_token   BLOB,
    -- The sandbox's address on the sandbox network, NULL while it holds none (sandboxes.SQLAddresses).
    ipv4          TEXT,
    -- The agent CLIs' versions its flowd last reported (JSON object, harness id → version); '' none yet.
    harnesses     TEXT NOT NULL DEFAULT '',
    last_used_at  TEXT,
    started_at    TEXT,
    created_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    updated_at    TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now'))
);
CREATE UNIQUE INDEX sandboxes_ipv4 ON sandboxes (ipv4);
