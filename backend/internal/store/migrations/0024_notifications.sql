-- Push notifications to the owner's browsers. A row is one browser's push subscription: the push service URL
-- (endpoint) and the keys the payload is encrypted for. vapid_key is the server's public key the browser subscribed
-- with: a row made under another key is useless and goes at the next send. At most 10 rows are kept, the newest by
-- updated_at. last_success_at NULL: nothing delivered yet.
CREATE TABLE push_subscriptions (
    id TEXT PRIMARY KEY,
    endpoint TEXT NOT NULL UNIQUE,
    p256dh TEXT NOT NULL,
    auth TEXT NOT NULL,
    vapid_key TEXT NOT NULL,
    user_agent TEXT NOT NULL DEFAULT '',
    created_at TEXT NOT NULL,
    updated_at TEXT NOT NULL,
    last_success_at TEXT
);
-- The owner's switches, one per kind of notification; all on until the owner turns one off.
ALTER TABLE owner_profile ADD COLUMN notify_needs_you INTEGER NOT NULL DEFAULT 1 CHECK (notify_needs_you IN (0, 1));
ALTER TABLE owner_profile ADD COLUMN notify_turn_done INTEGER NOT NULL DEFAULT 1 CHECK (notify_turn_done IN (0, 1));
ALTER TABLE owner_profile ADD COLUMN notify_turn_failed INTEGER NOT NULL DEFAULT 1 CHECK (notify_turn_failed IN (0, 1));
ALTER TABLE owner_profile ADD COLUMN notify_system INTEGER NOT NULL DEFAULT 1 CHECK (notify_system IN (0, 1));
