-- The modes accept_edits and full_access are gone: Flow offers plan and auto only. They stayed writable until now
-- (the API, MCP create_session, a child's mode and cap copied from its parent, Claude's "allow always" setMode). Like
-- 0018 and 0048 they move to auto, the cap too; a change kept for a stopped host as well. The CHECKs of 0001 still
-- name them; nothing writes them any more. metering_permission_requests keeps the mode a request was asked in.
UPDATE sessions SET mode = 'auto' WHERE mode IN ('accept_edits', 'full_access');
UPDATE sessions SET mode_cap = 'auto' WHERE mode_cap IN ('accept_edits', 'full_access');
UPDATE session_pending_settings SET mode = 'auto' WHERE mode IN ('accept_edits', 'full_access');
