-- Marks from before a reply had to end with a question to be read at all (internal/decisions, closingQuestion): many
-- stand on leftovers a finished report listed, and a session nobody writes to again would keep its mark for good.
-- Nothing reads an old reply again, so a mark stays where the text the model read ends with a question: its last line
-- (rtrim takes all but line breaks off the end) holds a question mark and is no list item, heading, table or quote.
UPDATE sessions SET owner_ask_seq = 0 WHERE owner_ask_seq > 0 AND id NOT IN (
    SELECT s.id FROM sessions s JOIN (
        SELECT session_id, seq, substr(input, length(rtrim(input, replace(input, char(10), ''))) + 1) AS line
        FROM course_decisions
    ) d ON d.session_id = s.id AND d.seq = s.owner_ask_seq
    WHERE d.line LIKE '%?%' AND d.line NOT GLOB '[-*+•] *' AND d.line NOT GLOB '[0-9][.)] *'
        AND d.line NOT GLOB '[0-9][0-9][.)] *' AND d.line NOT GLOB '[#|> ]*'
);
