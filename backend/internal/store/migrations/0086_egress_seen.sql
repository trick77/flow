-- Up to when the owner has seen the unapproved egress targets (the Unapproved tab): one mark for every device. NULL:
-- never opened, every unapproved target counts as unseen.
ALTER TABLE owner_profile ADD COLUMN egress_seen_at TEXT;
