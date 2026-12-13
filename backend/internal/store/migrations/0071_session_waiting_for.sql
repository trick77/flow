-- waiting_for: what the session waits for while its status is approval, question or plan (the permission's excerpt,
-- a secret's name only, the first question, the plan's first line), on one line and cut; '' otherwise.
ALTER TABLE sessions ADD COLUMN waiting_for TEXT NOT NULL DEFAULT '';
