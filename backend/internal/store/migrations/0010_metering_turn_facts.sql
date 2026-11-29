-- A subagent tool call as it started: the opening row a finished call is matched with. Same tool id, a seq below
-- the finish's, and no finish of that id in between, so a reused call id does not close an old start. The agent's
-- type is a category and comes from the event's own field, not from the input, whose prompt is not kept.
CREATE TABLE metering_subagent_starts (
    id          TEXT PRIMARY KEY NOT NULL,
    session_id  TEXT NOT NULL,
    project_id  TEXT NOT NULL,
    seq         INTEGER NOT NULL,
    turn        TEXT NOT NULL DEFAULT '',
    tool_id     TEXT NOT NULL,
    -- The subagent type the call asked for (general-purpose, Explore), cut to 100 bytes; '' when the event names none.
    agent_type  TEXT NOT NULL DEFAULT '',
    -- 1 when the call returned at once and its task runs on: its finish says the launch worked, not how the task
    -- ended (the finish's duration_ms and status are the launch's).
    background  INTEGER NOT NULL DEFAULT 0,
    at          TEXT NOT NULL,
    recorded_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq)
);

-- Every finished tool, of every kind, looks its start up: this keeps that read off a scan.
CREATE INDEX metering_subagent_starts_tool ON metering_subagent_starts (session_id, tool_id);

-- One row per finished subagent tool call, with its start's row read at the finish.
CREATE TABLE metering_subagents (
    id                TEXT PRIMARY KEY NOT NULL,
    session_id        TEXT NOT NULL,
    project_id        TEXT NOT NULL,
    parent_session_id TEXT,
    -- The tool.finished event's position in the session's log.
    seq               INTEGER NOT NULL,
    turn              TEXT NOT NULL DEFAULT '',
    tool_id           TEXT NOT NULL,
    agent_type        TEXT NOT NULL DEFAULT '',
    -- Copied from the start: 1 when the call returned at once and its task runs on, so duration_ms and status are
    -- the launch's, not the task's.
    background        INTEGER NOT NULL DEFAULT 0,
    started_at        TEXT NOT NULL,
    ended_at          TEXT NOT NULL,
    duration_ms       INTEGER NOT NULL,
    status            TEXT NOT NULL,
    recorded_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq)
);
CREATE INDEX metering_subagents_time ON metering_subagents (started_at);

-- One row per commits.added: the commits a turn added to one worktree's branch. Counts only, no messages; the head
-- commit is not kept, nothing reads it.
CREATE TABLE metering_commits (
    id                TEXT PRIMARY KEY NOT NULL,
    session_id        TEXT NOT NULL,
    project_id        TEXT NOT NULL,
    parent_session_id TEXT,
    seq               INTEGER NOT NULL,
    turn              TEXT NOT NULL DEFAULT '',
    repo              TEXT NOT NULL,
    commits           INTEGER NOT NULL,
    -- Commits on the branch that its base ref does not have, when the turn ended.
    ahead             INTEGER NOT NULL,
    at                TEXT NOT NULL,
    recorded_at       TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ', 'now')),
    UNIQUE (session_id, seq)
);

-- A pull request opens once per session: a later tool result naming the same one at another seq conflicts here and
-- is left out, so the opened count does not grow with every tool that mentions it.
CREATE UNIQUE INDEX metering_pull_requests_opened ON metering_pull_requests (session_id, repo, number)
    WHERE action = 'opened';
