-- The agent CLIs' versions the sandbox's flowd last reported (JSON object, harness id → version); '' none yet.
ALTER TABLE sandboxes ADD COLUMN harnesses TEXT NOT NULL DEFAULT '';
