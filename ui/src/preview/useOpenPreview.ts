import { useTranslation } from "react-i18next";

import { clear, showFailure } from "../notify";
import { openPreview, type OpenResult } from "./openPreview";

// previewSlot is the one notice slot a session's opens share: another open
// takes the old failure down.
export const previewSlot = (sessionId: string) => `preview-open-${sessionId}`;

// useOpenPreview opens previews from a session's view and tells a failure in
// its notice slot. Both answer whether the tab opened. Call them inside the
// click: the tab opens before any await.
export function useOpenPreview(sessionId: string) {
  const { t } = useTranslation("preview");
  // follow tells the outcome of a tab opened another way (openInTab, another
  // session's preview).
  const follow = async (tab: Promise<OpenResult>): Promise<boolean> => {
    const slot = previewSlot(sessionId);
    clear(slot);
    const r = await tab;
    if (r === "opened") return true;
    showFailure(
      slot,
      r === "blocked"
        ? t("popupBlocked")
        : `${t("openFailed")} ${t(r, { ns: "errors" })}`,
    );
    return false;
  };
  const open = (port: number, to?: string) =>
    follow(openPreview(sessionId, port, to));
  return { open, follow };
}
