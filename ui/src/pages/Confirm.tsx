import type { ReactNode } from "react";

// Confirm asks inline, below its row, before something is removed. The caller
// closes it: on cancel at once, on confirm when its request is through.
export function Confirm({
  label,
  action,
  cancel,
  busy,
  onConfirm,
  onCancel,
  children,
}: {
  label: string;
  action: string;
  cancel: string;
  busy: boolean;
  onConfirm: () => void;
  onCancel: () => void;
  children: ReactNode;
}) {
  return (
    <div className="confirm" role="alertdialog" aria-label={label}>
      {children}
      <div className="row-inline">
        <button
          type="button"
          className="btn sm danger"
          disabled={busy}
          onClick={onConfirm}
        >
          {action}
        </button>
        <button type="button" className="btn sm ghost" onClick={onCancel}>
          {cancel}
        </button>
      </div>
    </div>
  );
}
