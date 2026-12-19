import {
  useId,
  useLayoutEffect,
  useRef,
  useState,
  type KeyboardEvent,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, provideSecret, replyPermission } from "../api";
import type { ErrorCode } from "../api/types.gen";
import type { PermissionDecision, Provider } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import { isComposingKey } from "../shell/composingKey";
import { useAgentName } from "./agentName";
import type { PermissionItem } from "./fold";

// secretInput reads what a secret request names: the secret's name and why
// the agent wants it. Anything else in the input is ignored.
export function secretInput(input: unknown): {
  name?: string;
  purpose?: string;
} {
  if (typeof input !== "object" || input === null) return {};
  const o = input as { name?: unknown; purpose?: unknown };
  const text = (v: unknown) =>
    typeof v === "string" && v.trim() !== "" ? v : undefined;
  return { name: text(o.name), purpose: text(o.purpose) };
}

// A NUL never comes out of a translation: it marks where the name goes.
const SLOT = "\u0000";

// Resolved is the compact row a secret request leaves: provided, declined or
// expired, the name in mono.
function Resolved({ item }: { item: PermissionItem }) {
  const { t } = useTranslation("timeline");
  const { name } = secretInput(item.request.input);
  const d: PermissionDecision = item.decision ?? "expired";
  const provided = d === "allow_once" || d === "allow_always";
  const outcome = provided ? "provided" : d === "deny" ? "declined" : null;
  let text;
  if (outcome === null) {
    text = (
      <>
        {t("resolved.expired")}
        {name !== undefined && (
          <>
            {" "}
            <span className="mono">{name}</span>
          </>
        )}
      </>
    );
  } else if (name === undefined) {
    text = t(`secretResolvedUnnamed.${outcome}`);
  } else {
    const [before, after = ""] = t(`secretResolved.${outcome}`, {
      name: SLOT,
    }).split(SLOT);
    text = (
      <>
        {before}
        <span className="mono">{name}</span>
        {after}
      </>
    );
  }
  return (
    <div className={provided ? "resolved" : "resolved denied"}>
      <Icon name={provided ? "check" : "x"} />
      <span className="what">{text}</span>
    </div>
  );
}

// blank reports a value the server would refuse as empty: nothing but the
// white space its secretEdge (backend/internal/timeline/timeline.go) trims,
// Unicode White_Space and U+FEFF. JavaScript's \s is that set without U+0085,
// so it is added; trim() alone strips U+FEFF but keeps U+0085, Go's TrimSpace
// does the opposite.
function blank(value: string): boolean {
  return /^[\s\u0085]*$/.test(value);
}

// Lines the field grows to before it scrolls.
const MAX_LINES = 5;

// Pending asks the owner for the value. The value lives in this component's
// state only: no store, no storage, no URL, no error text; it is gone once
// handed over, and with the component once the request resolves.
function Pending({
  item,
  sessionId,
  provider,
}: {
  item: PermissionItem;
  sessionId: string;
  provider?: Provider;
}) {
  const { t } = useTranslation("timeline");
  const agent = useAgentName(provider);
  const fieldId = useId();
  const field = useRef<HTMLTextAreaElement>(null);
  const [value, setValue] = useState("");
  const [shown, setShown] = useState(false);
  const [sent, setSent] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const r = item.request;
  const { name, purpose } = secretInput(r.input);

  // One line, growing with the value up to MAX_LINES.
  useLayoutEffect(() => {
    const el = field.current;
    if (!el) return;
    el.style.height = "auto";
    const cs = getComputedStyle(el);
    const line = parseFloat(cs.lineHeight) || 20;
    const padY =
      (parseFloat(cs.paddingTop) || 0) + (parseFloat(cs.paddingBottom) || 0);
    const border = el.offsetHeight - el.clientHeight;
    const max = line * MAX_LINES + padY + border;
    el.style.height = `${Math.min(el.scrollHeight + border, max)}px`;
  }, [value]);

  const fail = (err: unknown) => {
    setSent(false);
    setError(errorCode(err));
  };
  const handOver = () => {
    if (blank(value) || sent) return;
    setSent(true);
    setError(null);
    provideSecret(sessionId, r.requestId, value).then(() => {
      setValue("");
      setShown(false);
    }, fail);
  };
  const decline = () => {
    if (sent) return;
    setSent(true);
    setError(null);
    replyPermission(sessionId, r.requestId, "deny").catch(fail);
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key !== "Enter" || !(e.metaKey || e.ctrlKey)) return;
    if (isComposingKey(e)) return;
    e.preventDefault();
    handOver();
  };

  const label =
    name !== undefined ? t("secretValue", { name }) : t("secretValueUnnamed");
  return (
    <div className="card perm secret" data-testid={item.key}>
      <div className="card-h">
        <Icon name="key" className="file-ic" />
        <div className="grow">
          <div className="card-title">
            {t("permissionTitle.secret", { agent })}
          </div>
        </div>
        <span className="label-pill pill-sun">{t("secretNeeded")}</span>
      </div>
      <div className="card-b">
        {(purpose !== undefined || name !== undefined) && (
          <div className="secret-what">
            {purpose !== undefined && (
              <p className="secret-purpose">{purpose}</p>
            )}
            {name !== undefined && (
              <span className="secret-name mono">{name}</span>
            )}
          </div>
        )}
        <label className="sr-only" htmlFor={fieldId}>
          {label}
        </label>
        <div className="secret-field">
          <textarea
            ref={field}
            id={fieldId}
            className={shown ? "secret-input" : "secret-input masked"}
            name="flow-handover"
            rows={1}
            value={value}
            readOnly={sent}
            autoComplete="off"
            autoCapitalize="off"
            autoCorrect="off"
            spellCheck={false}
            data-1p-ignore="true"
            data-lpignore="true"
            data-bwignore="true"
            data-form-type="other"
            onChange={(e) => setValue(e.target.value)}
            onKeyDown={onKeyDown}
          />
          <button
            className="btn ghost secret-toggle"
            type="button"
            aria-controls={fieldId}
            aria-pressed={shown}
            onClick={() => setShown((s) => !s)}
          >
            {shown ? t("secretHide") : t("secretShow")}
          </button>
        </div>
        <p className="card-sub secret-note">{t("secretNote")}</p>
        {error && (
          <p className="card-error" role="alert">
            {error === "request_not_pending"
              ? t("secretNotOpen")
              : t(error, { ns: "errors" })}
          </p>
        )}
      </div>
      <div className="card-foot">
        <button
          className="btn primary"
          type="button"
          disabled={blank(value) || sent}
          onClick={handOver}
        >
          {t("secretHandOver")}
        </button>
        <button
          className="btn ghost"
          type="button"
          disabled={sent}
          onClick={decline}
        >
          {t("secretDecline")}
        </button>
      </div>
    </div>
  );
}

// SecretCard asks the owner for a secret the agent requested (a permission
// request of kind secret): the value goes to the server's secrets route,
// Decline is the ordinary deny. Like the permission card it stays disabled
// after an answer until permission.resolved arrives, then shrinks to a row.
export function SecretCard({
  item,
  sessionId,
  provider,
}: {
  item: PermissionItem;
  sessionId: string;
  provider?: Provider;
}) {
  if (item.decision !== undefined) return <Resolved item={item} />;
  return <Pending item={item} sessionId={sessionId} provider={provider} />;
}
