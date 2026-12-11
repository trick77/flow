-- The sandbox's host rules, one list for the whole sandbox: pattern is a host or *.domain (every name below domain),
-- port NULL covers 443 and 80. verdict allow or deny. kind net: pattern is an IPv4 network (a.b.c.d/n), always deny
-- without a port, checked against every resolved address in every mode, even for allowed hosts. project_id is the project that asked first (NULL: added by
-- hand, or the origin was unknown); the project's delete takes its rules with it, the next connection asks again.
-- session_id only notes the session that asked (no key: archived sessions go before their project). from_env: seeded
-- from the retired BACKEND_EGRESS_DENY at start.
CREATE TABLE egress_rules (
    id          INTEGER PRIMARY KEY,
    kind        TEXT NOT NULL DEFAULT 'host' CHECK (kind IN ('host', 'net')),
    pattern     TEXT NOT NULL,
    port        INTEGER CHECK (port BETWEEN 1 AND 65535),
    verdict     TEXT NOT NULL CHECK (verdict IN ('allow', 'deny')),
    project_id  TEXT REFERENCES projects (id) ON DELETE CASCADE,
    session_id  TEXT,
    from_env    INTEGER NOT NULL DEFAULT 0 CHECK (from_env IN (0, 1)),
    created_at  TEXT NOT NULL,
    CHECK (kind = 'host' OR (verdict = 'deny' AND port IS NULL))
);
-- One rule per pattern and port, no port counting as one value (a plain unique key lets any number of NULLs through).
CREATE UNIQUE INDEX egress_rules_key ON egress_rules (pattern, coalesce(port, 0));

-- What happens to a host no rule names: off (allowed and logged), ask (the owner is asked), strict (refused).
ALTER TABLE owner_profile ADD COLUMN egress_mode TEXT NOT NULL DEFAULT 'off'
    CHECK (egress_mode IN ('off', 'ask', 'strict'));
