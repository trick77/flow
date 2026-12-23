-- Marks from before a reply had to end with a question to be read at all (internal/decisions, closingQuestion): many
-- stand on leftovers a finished report listed, and a session nobody writes to again would keep its mark for good.
UPDATE sessions SET owner_ask_seq = 0;
