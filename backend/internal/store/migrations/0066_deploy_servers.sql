-- Deploy servers: Docker hosts running the deploy agent, asked live for what runs there. Flow keeps only how to reach
-- one: its URL and its bearer token, sealed with Flow's seal key.
CREATE TABLE deploy_servers (
    id TEXT PRIMARY KEY,
    name TEXT NOT NULL UNIQUE,
    url TEXT NOT NULL,
    token BLOB NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);
