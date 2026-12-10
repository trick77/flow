-- Ideas the owner keeps for a project: a thought typed as "/idea …" in a session's message box, which Flow stores
-- instead of sending it to the agent. They are listed where a new session of the project starts. done_at NULL is
-- an open idea. A deleted project takes its ideas along.
CREATE TABLE project_ideas (
    id TEXT PRIMARY KEY,
    project_id TEXT NOT NULL REFERENCES projects (id) ON DELETE CASCADE,
    text TEXT NOT NULL,
    created_at TEXT NOT NULL,
    done_at TEXT
);

CREATE INDEX project_ideas_project ON project_ideas (project_id, created_at);
