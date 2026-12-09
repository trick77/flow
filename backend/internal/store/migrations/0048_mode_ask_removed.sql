-- The mode ask is gone. 0018 moved the rows of its day to auto, but ask stayed writable until now (the API, a
-- child's mode and cap copied from its parent, the log mirror), and 0018 left mode_cap alone. Both follow 0018: auto.
-- A cap is the parent's mode when the child started, which 0018 moved the same way. The CHECKs of 0001 still name
-- ask; nothing writes it any more.
UPDATE sessions SET mode = 'auto' WHERE mode = 'ask';
UPDATE sessions SET mode_cap = 'auto' WHERE mode_cap = 'ask';
