-- title_pending: the helper model is asked for the session's title and has not answered yet; the browser shows a
-- placeholder meanwhile. title_source stays 'derived' (title holds the first message's line, the fallback): a new
-- title_source value would need the sessions table rebuilt for its CHECK. Cleared by the helper's title, its failure,
-- an owner's rename, and at the server's start for a call a shutdown cut off.
ALTER TABLE sessions ADD COLUMN title_pending INTEGER NOT NULL DEFAULT 0 CHECK (title_pending IN (0, 1));
