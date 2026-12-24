-- When the stored single-host allow rules of generated names were grouped into their *.domain pattern once
-- (egress.Service.GroupStored): NULL: never attempted; a time: attempted, set before the attempt, so exactly one
-- ever runs (a single-host rule stored later must never be widened by itself).
ALTER TABLE owner_profile ADD COLUMN egress_grouped_at TEXT;
