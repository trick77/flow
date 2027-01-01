-- in_prompt: the finding is in the prompt of its target's session, written before that session is made. A finding a
-- push adds to the target later is not, and moves to a follow-up target. Findings of targets that had their session
-- before count as in its prompt.
ALTER TABLE signal_findings ADD COLUMN in_prompt INTEGER NOT NULL DEFAULT 0 CHECK (in_prompt IN (0, 1));
UPDATE signal_findings SET in_prompt = 1
WHERE target_id IN (SELECT signal_target_id FROM sessions WHERE signal_target_id IS NOT NULL);
