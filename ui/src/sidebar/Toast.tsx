import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import { SIDEBAR_ID } from "../shell/drawer";
import { Icon } from "../shell/Icon";
import type { Notice } from "./useSessionActions";

// Toast is the notice after a row's action, floating over the app (bottom
// right; on narrow screens at the top, over the drawer) rather than in the
// sidebar, so the rail shows it too. Its Undo while the action can be taken
// back; Escape or the close button dismisses it.
//
// The toast leaves with its buttons: focus in it goes to the sidebar's first
// row before, not to the page's body.
function leaving(box: HTMLElement, then: () => void) {
  if (box.contains(document.activeElement)) {
    document
      .querySelector<HTMLElement>(`#${SIDEBAR_ID} nav.sb-list .srow`)
      ?.focus();
  }
  then();
}

export function Toast({
  notice,
  onDismiss,
}: {
  notice: Notice | null;
  onDismiss?: () => void;
}) {
  const { t } = useTranslation("sidebar");
  if (!notice) return null;
  const undo = notice.undo;
  return createPortal(
    <div
      className={notice.error ? "sb-toast is-error" : "sb-toast"}
      role={notice.error ? "alert" : "status"}
      onKeyDown={(e) => {
        if (e.key !== "Escape" || !onDismiss) return;
        e.stopPropagation();
        leaving(e.currentTarget, onDismiss);
      }}
    >
      <span className="tx" title={notice.text}>
        {notice.text}
      </span>
      {undo && (
        <button
          type="button"
          className="undo"
          onClick={(e) =>
            leaving(e.currentTarget.parentElement as HTMLElement, undo)
          }
        >
          {t("undo")}
        </button>
      )}
      {onDismiss && (
        <button
          type="button"
          className="close"
          aria-label={t("dismiss")}
          title={t("dismiss")}
          onClick={(e) =>
            leaving(e.currentTarget.parentElement as HTMLElement, onDismiss)
          }
        >
          <Icon name="x" />
        </button>
      )}
    </div>,
    document.body,
  );
}
