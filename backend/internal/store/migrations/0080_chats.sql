-- The Flow chat: a question-and-answer thread across all projects. A chat runs in the sandbox like a session but
-- has no row in sessions and no project. followed_seq is up to which event its follower processed, answered_seq
-- the event of the last turn end, seen_seq up to which the owner has seen it: answered_seq > seen_seq reads as
-- unread. A row with removed_at set is removed and waits for its sandbox cleanup.
CREATE TABLE chats (
    id TEXT PRIMARY KEY,
    title TEXT NOT NULL,
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    running INTEGER NOT NULL DEFAULT 0,
    failed INTEGER NOT NULL DEFAULT 0,
    followed_seq INTEGER NOT NULL DEFAULT 0,
    answered_seq INTEGER NOT NULL DEFAULT 0,
    seen_seq INTEGER NOT NULL DEFAULT 0,
    removed_at TEXT
);
