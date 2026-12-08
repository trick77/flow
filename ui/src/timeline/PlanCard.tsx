import { useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, replyPlan } from "../api";
import type { ErrorCode, PlanAnswer, SessionRole } from "../api/types.gen";
import { aboveCap } from "../composer/catalog";
import { modeKeys } from "../composer/modes";
import { Picker, type PickerOption } from "../composer/Picker";
import type { PermissionMode } from "../contract/events.gen";
import { Icon } from "../shell/Icon";
import type { PlanItem } from "./fold";
import { Markdown } from "./Markdown";

// What the card offers until the catalog has loaded: the catalog's own list.
const DEFAULT_MODES: readonly PermissionMode[] = ["plan", "auto"];

// continueModes are the modes an approved plan can continue in: every mode
// but plan itself, in the catalog's order, those above the cap (by the
// contract's order, so a cap the catalog does not list still holds) left out.
export function continueModes(
  modes: readonly PermissionMode[],
  cap?: PermissionMode,
): PermissionMode[] {
  return modes.filter(
    (m) => m !== "plan" && m in modeKeys && !aboveCap(m, cap),
  );
}

// defaultContinueMode: the session's mode when it is offered (never plan),
// else auto for an orchestrator session (offered only within the cap), else
// the most careful one offered.
export function defaultContinueMode(
  offered: readonly PermissionMode[],
  current?: PermissionMode,
  role?: SessionRole,
): PermissionMode | undefined {
  if (current && offered.includes(current)) return current;
  if (role === "orchestrator" && offered.includes("auto")) return "auto";
  return offered[0];
}

// PlanStatus is a plan's state in one line: waiting, or how it was decided.
// The card shows it once the plan is no longer open, the plan panel always.
export function PlanStatus({ item }: { item: PlanItem }) {
  const { t } = useTranslation("timeline");
  if (item.open) {
    return <span className="label-pill pill-sun">{t("awaitingApproval")}</span>;
  }
  return <Resolved item={item} />;
}

function Resolved({ item }: { item: PlanItem }) {
  const { t } = useTranslation("timeline");
  const r = item.resolved;
  if (r?.decision === "approved") {
    return (
      <div className="resolved">
        <Icon name="check" />
        <span className="what">
          {t("planApproved")}
          {r.mode && r.mode in modeKeys && (
            <>
              {t("separator")}
              {t("planApprovedMode", {
                mode: t(modeKeys[r.mode].label, { ns: "composer" }),
              })}
            </>
          )}
        </span>
      </div>
    );
  }
  if (r?.decision === "rejected") {
    return (
      <div className="resolved note">
        <Icon name="map" />
        <span className="what">
          {t("planRejected")}
          {r.feedback && (
            <>
              {t("separator")}
              {r.feedback}
            </>
          )}
        </span>
      </div>
    );
  }
  return (
    <div className="resolved denied">
      <Icon name="x" />
      <span className="what">{t("planExpired")}</span>
    </div>
  );
}

// PlanCard shows the plan the agent presents, as Markdown, with Approve (in
// the mode the session continues in) and Keep planning (with feedback for
// the agent). Once resolved, or once its turn ended undecided, it shrinks to
// one line.
export function PlanCard({
  item,
  sessionId,
  modes = DEFAULT_MODES,
  modeCap,
  mode,
  role,
}: {
  item: PlanItem;
  sessionId: string;
  // The catalog's modes, least to most permissive; the cap bounds them.
  modes?: readonly PermissionMode[];
  modeCap?: PermissionMode;
  // The session's mode now.
  mode?: PermissionMode;
  // The session's role: an orchestrator session continues in auto.
  role?: SessionRole;
}) {
  const { t } = useTranslation("timeline");
  const offered = continueModes(modes, modeCap);
  const [chosen, setChosen] = useState<PermissionMode>();
  const [rejecting, setRejecting] = useState(false);
  const [feedback, setFeedback] = useState("");
  const [sent, setSent] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  if (!item.open) return <Resolved item={item} />;

  const next = chosen ?? defaultContinueMode(offered, mode, role);
  const reply = (answer: PlanAnswer) => {
    setSent(true);
    setError(null);
    replyPlan(sessionId, item.request.requestId, answer).catch(
      (err: unknown) => {
        setSent(false);
        setError(errorCode(err));
      },
    );
  };
  const sendFeedback = () => {
    const text = feedback.trim();
    reply({
      decision: "rejected",
      ...(text === "" ? {} : { feedback: text }),
    });
  };
  const options: PickerOption<PermissionMode>[] = offered.map((m) => ({
    value: m,
    label: t(modeKeys[m].label, { ns: "composer" }),
    warn: m === "full_access",
  }));

  return (
    <div className="card plan" data-testid={item.key}>
      <div className="card-h">
        <Icon name="map" className="file-ic" />
        <div className="grow">
          <div className="card-title">{t("plan")}</div>
        </div>
        <span className="label-pill pill-sun">{t("awaitingApproval")}</span>
      </div>
      <div className="card-b answer plan-body">
        <Markdown text={item.request.plan} />
      </div>
      {error && (
        <p className="card-error q-error" role="alert">
          {t(error, { ns: "errors" })}
        </p>
      )}
      {rejecting ? (
        <div className="card-foot plan-feedback">
          <textarea
            className="plan-fb"
            rows={2}
            aria-label={t("planFeedback")}
            placeholder={t("planFeedback")}
            value={feedback}
            readOnly={sent}
            autoFocus
            onChange={(e) => setFeedback(e.target.value)}
            onKeyDown={(e) => {
              if (e.repeat) return;
              // Safari: the Enter confirming an IME candidate comes after
              // compositionend, isComposing false, keyCode 229.
              if (e.nativeEvent.isComposing || e.nativeEvent.keyCode === 229) {
                return;
              }
              if (e.key !== "Enter" || e.shiftKey) return;
              e.preventDefault();
              // A bare rejection goes only through the button.
              if (!sent && feedback.trim() !== "") sendFeedback();
            }}
          />
          <div className="row-inline">
            <button
              className="btn primary"
              type="button"
              disabled={sent}
              onClick={sendFeedback}
            >
              {t("sendFeedback")}
            </button>
            <button
              className="btn ghost"
              type="button"
              disabled={sent}
              onClick={() => setRejecting(false)}
            >
              {t("cancel")}
            </button>
          </div>
        </div>
      ) : (
        <div className="card-foot">
          <button
            className="btn primary"
            type="button"
            disabled={sent}
            onClick={() =>
              reply(
                next
                  ? { decision: "approved", mode: next }
                  : { decision: "approved" },
              )
            }
          >
            {t("approvePlan")}
          </button>
          {next && options.length > 1 && (
            <Picker
              label={t("continueIn", {
                mode: t(modeKeys[next].label, { ns: "composer" }),
              })}
              heading={t("continueInLabel")}
              value={next}
              options={options}
              onChange={setChosen}
              disabled={sent}
            >
              <Icon name="shield" />
              <span>{t(modeKeys[next].label, { ns: "composer" })}</span>
            </Picker>
          )}
          <button
            className="btn"
            type="button"
            disabled={sent}
            onClick={() => setRejecting(true)}
          >
            {t("keepPlanning")}
          </button>
        </div>
      )}
    </div>
  );
}
