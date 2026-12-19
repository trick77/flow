-- BACKEND_EGRESS_DENY is no longer read: no rule is seeded from it, a seeded one stays as a blocked rule by hand.
ALTER TABLE egress_rules DROP COLUMN from_env;
