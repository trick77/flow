import { useId, useState, type FormEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { ApiError, errorCode } from "../api";
import type { ErrorCode } from "../api/types.gen";
import { clear, show } from "../notify";
import { Icon } from "../shell";

// RowFailure is a refused save: the field the server named, if any, and its
// error code.
export type RowFailure = { field?: string; code: ErrorCode };

// Tone colours a row's value: muted for an empty one ("Not set"), warn for
// one that needs a look, err for a failure.
export type Tone = "muted" | "warn" | "err";

// Edit is what a row hands its editor: the draft, its setter, the field the
// server refused (if it named one), and the ids for the input's label and
// hint.
export type Edit<T> = {
  draft: T;
  set: (draft: T) => void;
  invalid?: string;
  inputId: string;
  hintId: string;
};

function Head({
  label,
  value,
  tone,
}: {
  label: string;
  value: ReactNode;
  tone?: Tone;
}) {
  return (
    <>
      <span className="set-row-label">{label}</span>
      <span className={`set-row-value${tone ? ` ${tone}` : ""}`}>{value}</span>
    </>
  );
}

// Toggle is a row's header: its label and value, and the chevron that says
// whether the panel below is open.
function Toggle({
  label,
  value,
  tone,
  open,
  panelId,
  disabled,
  onClick,
}: {
  label: string;
  value: ReactNode;
  tone?: Tone;
  open: boolean;
  panelId: string;
  disabled?: boolean;
  onClick: () => void;
}) {
  return (
    <button
      type="button"
      className="set-row-head"
      aria-expanded={open}
      aria-controls={panelId}
      disabled={disabled}
      onClick={onClick}
    >
      <Head label={label} value={value} tone={tone} />
      <Icon name="chevDown" className="set-row-chev" />
    </button>
  );
}

// SettingRow is one setting in one line: its label and current value. A
// click opens its editor below with the field's hint, Save and Cancel. The
// draft lives here: a row closed by its header keeps it, Cancel drops it, a
// save that goes through closes the row; one that fails keeps it open with
// why. Rows open on their own, several at once.
// saved is the stored value; dirty says whether a draft differs from it
// (default: not the same value), blocked whether a draft cannot be saved as
// it is. save stores a draft and resolves once stored. A refusal that names a
// field shows below the editor when fieldError has words for it; any other
// failure goes to the notices in slot.
export function SettingRow<T>({
  label,
  value,
  tone,
  hint,
  saved,
  dirty = (d) => d !== saved,
  blocked,
  save,
  slot,
  fieldError,
  saveLabel,
  busyLabel,
  children,
}: {
  label: string;
  value: ReactNode;
  tone?: Tone;
  hint?: ReactNode;
  saved: T;
  dirty?: (draft: T) => boolean;
  blocked?: (draft: T) => boolean;
  save: (draft: T) => Promise<unknown>;
  slot: string;
  fieldError?: (f: RowFailure) => ReactNode | undefined;
  saveLabel?: string;
  busyLabel?: string;
  children: (edit: Edit<T>) => ReactNode;
}) {
  const { t } = useTranslation("settings");
  const id = useId();
  const panelId = `${id}-panel`;
  const [open, setOpen] = useState(false);
  // undefined: nothing typed since the row last saved or cancelled; the
  // editor shows what is stored.
  const [draft, setDraft] = useState<T>();
  const [busy, setBusy] = useState(false);
  const [failure, setFailure] = useState<{
    field?: string;
    message: ReactNode;
  }>();

  const current = draft === undefined ? saved : draft;
  const canSave = dirty(current) && !blocked?.(current);

  const set = (d: T) => {
    clear(slot);
    setFailure(undefined);
    setDraft(d);
  };
  const cancel = () => {
    clear(slot);
    setFailure(undefined);
    setDraft(undefined);
    setOpen(false);
  };
  const submit = (e: FormEvent) => {
    e.preventDefault();
    // Enter in a text field submits even when Save is disabled.
    if (busy || !canSave) return;
    clear(slot);
    setFailure(undefined);
    setBusy(true);
    save(current).then(
      () => {
        setDraft(undefined);
        setOpen(false);
        setBusy(false);
      },
      (err: unknown) => {
        const f: RowFailure = {
          field: err instanceof ApiError ? err.field : undefined,
          code: errorCode(err),
        };
        const message = fieldError?.(f);
        if (message !== undefined) {
          setFailure({ field: f.field, message });
        } else {
          show(slot, {
            title: t("actionFailed", { ns: "notify" }),
            body: t(f.code, { ns: "errors" }),
            icon: "alert",
            error: true,
          });
        }
        setBusy(false);
      },
    );
  };

  return (
    <div
      className={`conn-row set-row${open ? " open" : ""}`}
      role="group"
      aria-label={label}
    >
      <Toggle
        label={label}
        value={value}
        tone={tone}
        open={open}
        panelId={panelId}
        // A save in flight settles in the open row: it neither closes nor
        // is cancelled under it.
        disabled={busy}
        onClick={() => setOpen((o) => !o)}
      />
      {open && (
        <form id={panelId} className="set-row-panel" onSubmit={submit}>
          <label className="sr" htmlFor={`${id}-input`}>
            {label}
          </label>
          {children({
            draft: current,
            set,
            invalid: failure?.field,
            inputId: `${id}-input`,
            hintId: `${id}-hint`,
          })}
          {failure && (
            <span className="err" role="alert">
              {failure.message}
            </span>
          )}
          {hint && (
            <span className="hint" id={`${id}-hint`}>
              {hint}
            </span>
          )}
          <div className="row-inline">
            <button
              type="submit"
              className="btn primary sm"
              disabled={busy || !canSave}
            >
              {busy ? (busyLabel ?? t("saving")) : (saveLabel ?? t("save"))}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={cancel}
            >
              {t("cancel")}
            </button>
          </div>
        </form>
      )}
    </div>
  );
}

// DisclosureRow is a row whose panel saves on its own (switches saved on
// change): it has Close, no Save.
export function DisclosureRow({
  label,
  value,
  tone,
  hint,
  children,
}: {
  label: string;
  value: ReactNode;
  tone?: Tone;
  hint?: ReactNode;
  children: ReactNode;
}) {
  const { t } = useTranslation("settings");
  const panelId = `${useId()}-panel`;
  const [open, setOpen] = useState(false);
  return (
    <div
      className={`conn-row set-row${open ? " open" : ""}`}
      role="group"
      aria-label={label}
    >
      <Toggle
        label={label}
        value={value}
        tone={tone}
        open={open}
        panelId={panelId}
        onClick={() => setOpen((o) => !o)}
      />
      {open && (
        <div id={panelId} className="set-row-panel">
          {children}
          {hint && <span className="hint">{hint}</span>}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => setOpen(false)}
            >
              {t("close")}
            </button>
          </div>
        </div>
      )}
    </div>
  );
}

// SettingLine is a row whose control sits in the line itself (a switch,
// buttons): nothing opens. note goes below, in small type.
export function SettingLine({
  label,
  value,
  tone,
  control,
  note,
}: {
  label: string;
  value?: ReactNode;
  tone?: Tone;
  control?: ReactNode;
  note?: ReactNode;
}) {
  return (
    <div className="conn-row set-row" role="group" aria-label={label}>
      <div className="set-row-head">
        <Head label={label} value={value} tone={tone} />
        {control && <span className="set-row-ctl">{control}</span>}
      </div>
      {note && <p className="set-row-note">{note}</p>}
    </div>
  );
}
