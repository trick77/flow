-- asked: the rule answers a question from the ask banner. A question from outside a session has no project, so
-- without it the rule reads as added by hand. Once set it stays, a later verdict by hand included. Older rows stay 0:
-- nothing tells them apart.
ALTER TABLE egress_rules ADD COLUMN asked INTEGER NOT NULL DEFAULT 0 CHECK (asked IN (0, 1));
