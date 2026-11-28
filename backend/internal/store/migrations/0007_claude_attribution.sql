-- Whether Claude Code adds its own attribution (the Co-Authored-By trailer, the PR line) to commits and pull
-- requests. Off unless the owner turns it on: Flow's settings layer then leaves Claude Code's default alone.
ALTER TABLE owner_profile ADD COLUMN claude_attribution INTEGER NOT NULL DEFAULT 0 CHECK (claude_attribution IN (0, 1));
