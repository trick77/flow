-- A host allowed for an hour, one row per host and port (port 0: 443 and 80, as egress_rules' NULL). An ended row
-- stays 7 days: up to its end the host's connections are decided, so it is no unapproved target until the sandbox
-- tries it again.
CREATE TABLE egress_allowances (
    host  TEXT NOT NULL,
    port  INTEGER NOT NULL,
    since TEXT NOT NULL,
    until TEXT NOT NULL,
    PRIMARY KEY (host, port)
);
