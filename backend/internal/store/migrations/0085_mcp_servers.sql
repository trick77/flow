-- MCP servers the owner defines once and switches on per project: reached over http, never a process in the
-- sandbox. A header's value is sealed when it is sensitive (a token), stored as typed otherwise; header names are
-- unique per server case-insensitively, which the service checks (HTTP compares them so). A row of
-- project_mcp_servers means the server is active in that project; none is by default. A project's or a server's
-- delete takes its activations along, a server's delete its headers.
CREATE TABLE mcp_servers (
    id TEXT PRIMARY KEY NOT NULL,
    name TEXT NOT NULL UNIQUE,
    url TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL
);

CREATE TABLE mcp_server_headers (
    server_id TEXT NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    value BLOB NOT NULL,
    sensitive INTEGER NOT NULL,
    PRIMARY KEY (server_id, name)
);

CREATE TABLE project_mcp_servers (
    project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    server_id TEXT NOT NULL REFERENCES mcp_servers (id) ON DELETE CASCADE,
    PRIMARY KEY (project_id, server_id)
);

CREATE INDEX project_mcp_servers_server ON project_mcp_servers (server_id);
