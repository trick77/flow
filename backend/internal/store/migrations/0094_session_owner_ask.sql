-- The seq of the last turn.ended whose reply leaves something to the owner, as the decision model read it
-- (internal/decisions, open_decision); 0: none. It holds while it is turn_end_seq: the next turn's end outdates it, so
-- nothing clears it and the answer may come before or after the mirror of its turn.ended.
ALTER TABLE sessions ADD COLUMN owner_ask_seq INTEGER NOT NULL DEFAULT 0;
