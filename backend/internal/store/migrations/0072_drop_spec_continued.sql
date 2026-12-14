-- A spec session stays one for its whole life. Those the owner had continued into building have been building since:
-- they become build sessions, which hold no approval.
UPDATE sessions SET kind = 'build', spec_approved_at = NULL WHERE spec_continued_at IS NOT NULL;
ALTER TABLE sessions DROP COLUMN spec_continued_at;
