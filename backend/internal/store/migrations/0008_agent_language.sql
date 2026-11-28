-- The language agents talk to the owner in, independent of the UI language. auto: no preference, the agent answers
-- in the language of the request (as before). de-CH: German as written in Switzerland, ss instead of the sharp s.
-- Only what the agent says to the owner; what it writes to the repository keeps the repository's language.
ALTER TABLE owner_profile ADD COLUMN agent_language TEXT NOT NULL DEFAULT 'auto'
    CHECK (agent_language IN ('auto', 'en', 'de', 'de-CH'));
