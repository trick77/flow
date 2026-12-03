-- Read-only API tokens: a client without the session cookie (an agent on another machine) reads logs and state with
-- one as a bearer header. Only the sha256 of the secret is stored (hash); prefix is its first 9 characters, enough to
-- tell tokens apart in the list and the log. expires_at NULL never expires; last_used_at is updated at most once a
-- minute.
CREATE TABLE api_tokens (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    hash TEXT NOT NULL UNIQUE,
    prefix TEXT NOT NULL,
    created_at TEXT NOT NULL,
    expires_at TEXT,
    last_used_at TEXT
);
