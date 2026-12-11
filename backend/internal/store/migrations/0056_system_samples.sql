-- The sandbox's load, one row a minute while it is warm: no row means it was stopped or unreachable, a gap in the
-- history. Rows older than 14 days are pruned. 0 in mem_max, processes or process_limit: unknown or no limit.
CREATE TABLE system_samples (
    at              TEXT PRIMARY KEY NOT NULL,
    cpu_some_avg10  REAL NOT NULL,
    cpu_full_avg10  REAL NOT NULL,
    mem_current     INTEGER NOT NULL,
    mem_max         INTEGER NOT NULL,
    processes       INTEGER NOT NULL,
    process_limit   INTEGER NOT NULL
);
