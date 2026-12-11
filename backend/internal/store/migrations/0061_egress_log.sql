-- The sandbox's outbound targets through Flow's proxy, one row per UTC day, host, port, verdict and project, counted.
-- verdict: allow (a rule or the built-in list), unlisted (no rule, the mode let it through), deny. project_id is NULL
-- when the origin is unknown or the project was deleted. Rows older than 30 days are pruned.
CREATE TABLE egress_log (
    day         TEXT NOT NULL,
    host        TEXT NOT NULL,
    port        INTEGER NOT NULL,
    verdict     TEXT NOT NULL CHECK (verdict IN ('allow', 'unlisted', 'deny')),
    project_id  TEXT REFERENCES projects (id) ON DELETE SET NULL,
    count       INTEGER NOT NULL,
    first_seen  TEXT NOT NULL,
    last_seen   TEXT NOT NULL
);
-- One row per key, no project counting as one value (a plain unique key lets any number of NULLs through): the
-- writer's upsert targets it.
CREATE UNIQUE INDEX egress_log_key ON egress_log (day, host, port, verdict, coalesce(project_id, ''));

-- A deleted project's rows join the rows without a project (SET NULL would make a second row of the same key, which
-- the index refuses, and the delete with it): counts added to an existing row, the rest moved over.
CREATE TRIGGER egress_log_project_deleted BEFORE DELETE ON projects
BEGIN
    UPDATE egress_log SET
        count = count + (SELECT p.count FROM egress_log p WHERE p.project_id = OLD.id AND p.day = egress_log.day
            AND p.host = egress_log.host AND p.port = egress_log.port AND p.verdict = egress_log.verdict),
        first_seen = min(first_seen, (SELECT p.first_seen FROM egress_log p WHERE p.project_id = OLD.id
            AND p.day = egress_log.day AND p.host = egress_log.host AND p.port = egress_log.port
            AND p.verdict = egress_log.verdict)),
        last_seen = max(last_seen, (SELECT p.last_seen FROM egress_log p WHERE p.project_id = OLD.id
            AND p.day = egress_log.day AND p.host = egress_log.host AND p.port = egress_log.port
            AND p.verdict = egress_log.verdict))
    WHERE project_id IS NULL AND EXISTS (SELECT 1 FROM egress_log p WHERE p.project_id = OLD.id
        AND p.day = egress_log.day AND p.host = egress_log.host AND p.port = egress_log.port
        AND p.verdict = egress_log.verdict);
    DELETE FROM egress_log WHERE project_id = OLD.id AND EXISTS (SELECT 1 FROM egress_log n
        WHERE n.project_id IS NULL AND n.day = egress_log.day AND n.host = egress_log.host
        AND n.port = egress_log.port AND n.verdict = egress_log.verdict);
    UPDATE egress_log SET project_id = NULL WHERE project_id = OLD.id;
END;
