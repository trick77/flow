-- An action the Flow chat's agent proposed (propose_action): Flow resolved its items and stores them, the agent
-- executes nothing; the owner applies it once from the chat. items is the JSON list of what it acts on, never capped
-- (for idea_create the texts, their ids the item indexes). applied_at is set when the apply claims the row, before
-- anything runs, so a second apply finds it taken; results is the JSON list of each applied item's outcome, written
-- when the apply is done (NULL with applied_at set: an apply under way, or one a restart cut off). A chat's delete
-- takes its proposals along.
CREATE TABLE chat_proposals (
    id TEXT PRIMARY KEY,
    chat_id TEXT NOT NULL REFERENCES chats (id) ON DELETE CASCADE,
    action TEXT NOT NULL,
    items TEXT NOT NULL,
    created_at TEXT NOT NULL,
    applied_at TEXT,
    results TEXT
);

CREATE INDEX chat_proposals_chat ON chat_proposals (chat_id);
