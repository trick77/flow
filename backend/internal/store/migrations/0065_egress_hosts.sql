-- What runs over an egress host, written once per host by the helper model in the background. host is the normalised
-- host or pattern as displayed (api.foo.com, *.foo.com). An empty description: asked, the model does not know the
-- host; it is never asked again. A host the model left out or a failed call stores nothing (asked again later).
CREATE TABLE egress_hosts (
    host        TEXT PRIMARY KEY,
    description TEXT NOT NULL DEFAULT '',
    asked_at    TEXT NOT NULL
);
