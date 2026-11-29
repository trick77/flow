-- The owner's standing instructions, appended to the system prompt of every new session in every project. One text,
-- line breaks allowed, at most 4000 bytes of UTF-8 (the API refuses more, and control characters but line break and
-- tab).
ALTER TABLE owner_profile ADD COLUMN agent_instructions TEXT NOT NULL DEFAULT ''
    CHECK (length(CAST(agent_instructions AS BLOB)) <= 4000);
