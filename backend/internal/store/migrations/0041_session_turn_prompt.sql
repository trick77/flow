-- turn_prompt: the head of the message that started the session's current or last turn, cut; '' before the first.
ALTER TABLE sessions ADD COLUMN turn_prompt TEXT NOT NULL DEFAULT '';
