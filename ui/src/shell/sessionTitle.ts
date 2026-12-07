import { useCallback } from "react";
import { useTranslation } from "react-i18next";

import type { SessionSummary } from "../api/types.gen";

// useSessionTitle gives the title a session shows. While the helper model is
// still naming it (titlePending) the server's title is only the first
// message's line, its fallback: the placeholder stands in until the helper's
// title or its failure arrives. Search and rename keep the real title.
export function useSessionTitle(): (
  s: Pick<SessionSummary, "title" | "titlePending">,
) => string {
  const { t } = useTranslation("common");
  return useCallback((s) => (s.titlePending ? t("newSession") : s.title), [t]);
}
