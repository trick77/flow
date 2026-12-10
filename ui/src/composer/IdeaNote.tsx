import { useTranslation } from "react-i18next";
import { formatDate } from "../i18n/format";

// IdeaTag stands in a box's bar while its text is an idea draft: where the
// idea goes, and that no agent gets it.
export function IdeaTag({ project }: { project?: string }) {
  const { t } = useTranslation("composer");
  return (
    <span className="idea-tag">
      <span>{project ? t("ideaFor", { project }) : t("ideaForNone")}</span>
      <span aria-hidden="true">·</span>
      <span className="idea-tag-rest">{t("ideaStays")}</span>
    </span>
  );
}

// IdeaSaved is the line under a box once its idea is kept, with the day it
// carries from now on.
export function IdeaSaved({
  project,
  createdAt,
}: {
  project?: string;
  createdAt: string;
}) {
  const { t } = useTranslation("composer");
  return (
    <p className="comp-note idea-saved" role="status">
      <span>{project ? t("ideaSaved", { project }) : t("ideaSavedNone")}</span>
      <span aria-hidden="true">·</span>
      <time dateTime={createdAt}>{formatDate(new Date(createdAt))}</time>
    </p>
  );
}
