-- kind: standard, or scratch (made without a repository as a throwaway place to work); adding a repository makes a
-- scratch project standard.
ALTER TABLE projects ADD COLUMN kind TEXT NOT NULL DEFAULT 'standard' CHECK (kind IN ('standard', 'scratch'));
-- Before this column the UI made scratch projects as projects without a repository named Scratch or Scratch N; nothing
-- else marks them, so their name is read here once.
UPDATE projects SET kind = 'scratch'
 WHERE (name = 'Scratch' OR (name GLOB 'Scratch [1-9]*' AND substr(name, 9) NOT GLOB '*[^0-9]*'))
   AND NOT EXISTS (SELECT 1 FROM project_repos r WHERE r.project_id = projects.id);
-- Scratch projects go by a lowercase name from now on. The name index is case-sensitive: a project whose lowercase name
-- another project holds keeps its name (it stays scratch).
UPDATE projects SET name = lower(name)
 WHERE kind = 'scratch' AND NOT EXISTS (SELECT 1 FROM projects q WHERE q.name = lower(projects.name));
