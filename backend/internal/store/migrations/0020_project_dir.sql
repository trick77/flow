-- The project's directory in the sandbox (layout.ProjectDir), chosen once and never renamed; '' until Flow fills it
-- in at its start for a project from before.
ALTER TABLE projects ADD COLUMN dir TEXT NOT NULL DEFAULT '';
CREATE UNIQUE INDEX projects_dir ON projects(dir) WHERE dir != '';
