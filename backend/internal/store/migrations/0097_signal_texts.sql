-- Radar's explanation of a vulnerability, one per vulnerability: it arrives after the findings that name it, and every
-- signal naming the vulnerability shows it. No foreign key: a retried push can bring the findings after the text.
CREATE TABLE signal_texts (
    vuln_id     TEXT PRIMARY KEY NOT NULL,
    plain       TEXT NOT NULL,
    written_at  TEXT NOT NULL,
    received_at TEXT NOT NULL
);
CREATE INDEX signal_findings_vuln ON signal_findings (vuln_id);
