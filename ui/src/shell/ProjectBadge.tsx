import type { Project } from "../api/types.gen";
import { badgeColor, projectBadge } from "./badge";

// ProjectBadge is a project's two-letter mark in its colour (badgeColor).
// name overrides the project's name; without a project the badge is grey.
export function ProjectBadge({
  project,
  name,
  className,
}: {
  project?: Pick<Project, "id" | "name" | "color">;
  name?: string;
  className?: string;
}) {
  const color = badgeColor(project);
  const cls = ["mono-badge", color && `bc-${color}`, className]
    .filter(Boolean)
    .join(" ");
  return (
    <span className={cls} aria-hidden="true">
      {projectBadge(name ?? project?.name ?? "")}
    </span>
  );
}
