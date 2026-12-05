-- legacy_sandboxes goes. Installations that ran a release from 0.1.26 on have moved to the one sandbox and dropped it
-- already; fresh databases get it from 0021 and lose it here. A database whose table still holds rows never finished
-- the move: Flow refuses to start before any migration runs (store.Open), so this never drops them.
DROP TABLE IF EXISTS legacy_sandboxes;
