-- The catalog offers plan and auto only: sessions stored in a mode nothing offers any more continue in auto.
UPDATE sessions SET mode = 'auto' WHERE mode IN ('ask', 'accept_edits', 'full_access');
