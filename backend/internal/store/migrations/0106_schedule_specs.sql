-- spec_request: the request a run's agent started a spec session with for what it left open, '' for none. It is that
-- session's client_id, so the target needs no second write once the session is there. spec_title is the session's title
-- at its start: later runs are told it, also when the session is deleted.
ALTER TABLE schedule_run_targets ADD COLUMN spec_request TEXT NOT NULL DEFAULT '';
ALTER TABLE schedule_run_targets ADD COLUMN spec_title TEXT NOT NULL DEFAULT '';
