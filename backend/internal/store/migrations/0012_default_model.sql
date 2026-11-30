-- The model a new session is preselected with: a model id of the agent catalog, or orchestrated (the fixed
-- orchestrated composition). The owner's default for every project, and a project's own one above it. Empty: none, the
-- catalog's default for the owner, the owner's for a project. At most 200 bytes, as a session's model.
ALTER TABLE owner_profile ADD COLUMN default_model TEXT NOT NULL DEFAULT ''
    CHECK (length(CAST(default_model AS BLOB)) <= 200);
ALTER TABLE projects ADD COLUMN default_model TEXT NOT NULL DEFAULT ''
    CHECK (length(CAST(default_model AS BLOB)) <= 200);
