import { useRef } from "react";
import { useTranslation } from "react-i18next";

import { useEscapeClose } from "../shell/useEscapeClose";

// InterruptConfirm asks before Interrupt & send kills a tool that has run for
// duration (longTool.ts). Escape cancels.
export function InterruptConfirm({
  duration,
  onConfirm,
  onCancel,
}: {
  duration: string;
  onConfirm: () => void;
  onCancel: () => void;
}) {
  const { t } = useTranslation("composer");
  const box = useRef<HTMLDivElement>(null);
  useEscapeClose(box, onCancel);
  return (
    <div
      ref={box}
      className="confirm queue-confirm"
      role="alertdialog"
      aria-label={t("interruptConfirmLabel")}
    >
      {t("interruptRunning", { duration })}
      <div className="row-inline">
        <button type="button" className="btn sm danger" onClick={onConfirm}>
          {t("interruptAction")}
        </button>
        <button type="button" className="btn sm ghost" onClick={onCancel}>
          {t("cancel")}
        </button>
      </div>
    </div>
  );
}
