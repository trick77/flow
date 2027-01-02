import { useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  SessionRoleEntry,
  SessionSummary,
} from "../api/types.gen";
import { modelLabel } from "../composer/catalog";
import { effortKeys } from "../composer/modes";
import { useAgentName } from "./agents";
import { useFloatingClose } from "./useEscapeClose";
import { compositionShortKey, ladderOf, wayOf, type Way } from "./wayOf";

// WayRole is a line of the way's roles: who works, on which model and
// effort, and how.
interface WayRole {
  name: string;
  model: string;
  effort?: string;
  via?: string;
  note?: string;
  // What it cost, ready to show; only where the host knows (the factory).
  cost?: string;
}

// WayCosts gives the roles of an orchestrated build their costs, in their
// order, and what no role covers (other), if anything.
export type WayCosts = (roles: readonly SessionRoleEntry[]) => {
  roles: string[];
  other?: string;
};

// WayView is a session's way as the recap's meta line shows it, its words
// ready: the line ("Reviewed · DeepSeek"), a sentence, the ladder of what
// guards the work and the roles with their models; no roles: the server has
// not named an orchestrated build's yet.
export interface WayView {
  way: Exclude<Way, "adhoc">;
  line: string;
  text: string;
  ladder: { plan: boolean; check: boolean; review: boolean };
  checkWhere?: string;
  roles: WayRole[];
}

const wayKeys = {
  spec: "waySpec",
  planned: "wayPlanned",
  reviewed: "wayReviewed",
} as const satisfies Record<Exclude<Way, "adhoc">, string>;

const roleKeys: Partial<
  Record<
    string,
    | "wayRoleOrchestrator"
    | "wayRoleImplementer"
    | "wayRolePlanReviewer"
    | "wayRoleCodeReview"
    | "wayRoleAcceptance"
    | "wayRoleExplore"
    | "wayRoleSpecWriter"
  >
> = {
  orchestrator: "wayRoleOrchestrator",
  implementer: "wayRoleImplementer",
  "plan-reviewer": "wayRolePlanReviewer",
  "code-reviewer": "wayRoleCodeReview",
  "acceptance-reviewer": "wayRoleAcceptance",
  Explore: "wayRoleExplore",
  "spec-writer": "wayRoleSpecWriter",
};

// useWayView is the session's way in words, its models named by the catalog;
// undefined for a session another one started and for an ad hoc one: its
// model stands under the composer, the line would only repeat it (owner
// decision). given: an orchestrated build's roles as the server names them
// (useSessionRoles); without them it shows none, as the catalog's composition
// is not who works in this build. costs: these roles carry what they cost.
export function useWayView(
  session: SessionSummary,
  catalog: AgentCatalog | undefined,
  given?: readonly SessionRoleEntry[],
  costs?: WayCosts,
): WayView | undefined {
  const { t } = useTranslation("shell");
  const { t: tc } = useTranslation("common");
  const agentName = useAgentName();
  const way = wayOf(session);
  if (!way || way === "adhoc") return undefined;
  const ladder = ladderOf(session);
  const own = modelLabel(catalog, session.provider, session.model);
  let what = own;
  let roles: WayRole[];
  if (way === "reviewed") {
    const key = compositionShortKey(session.composition);
    what = key ? tc(key) : (session.composition ?? "");
    const listed = given ?? [];
    const spent = listed.length > 0 ? costs?.(listed) : undefined;
    roles = listed.map((r, i) => {
      const key = roleKeys[r.name];
      return {
        name: key ? t(key) : r.name,
        model: modelLabel(catalog, r.provider, r.model),
        effort: r.effort && t(effortKeys[r.effort], { ns: "composer" }),
        via:
          r.name === "spec-writer"
            ? t("waySpecSession")
            : r.runs === "subagent"
              ? t("waySubagent")
              : agentName(r.provider),
        note:
          r.name === "implementer" && r.runs === "session"
            ? t("wayOwnSession")
            : undefined,
        cost: spent?.roles[i],
      };
    });
    if (spent?.other !== undefined)
      roles.push({
        name: t("wayRoleOther"),
        model: t("wayOtherAgents"),
        cost: spent.other,
      });
  } else {
    roles = [
      { name: t("wayRoleModel"), model: own, via: agentName(session.provider) },
    ];
    const reviewers =
      way === "spec"
        ? catalog?.providers
            .find((p) => p.provider === session.provider)
            ?.models.find((m) => m.id === session.model)?.specReviewers
        : undefined;
    for (const reviewer of reviewers ?? [])
      roles.push({
        name: t("wayRolePlanReviewer"),
        model: reviewer,
        via: agentName("opencode"),
      });
  }
  const text =
    way === "spec"
      ? t("wayTextSpec")
      : way === "planned"
        ? t("wayTextPlanned")
        : ladder.plan
          ? t("wayTextReviewed")
          : t("wayTextReviewedNoSpec");
  return {
    way,
    line: t("wayLine", {
      way: t(wayKeys[way]),
      sep: t("waySeparator"),
      what,
    }),
    text,
    ladder,
    checkWhere: ladder.check && way !== "spec" ? t("wayCheckWhere") : undefined,
    roles,
  };
}

// WayRoles is who does the work, on which model, and what it cost where
// known: in the recap's detail, and in the factory's narrow Summary card,
// where the cost takes the note's room.
export function WayRoles({ roles }: { roles: readonly WayRole[] }) {
  const { t } = useTranslation("shell");
  const costs = roles.some((r) => r.cost !== undefined);
  return (
    <dl className={costs ? "way-roles costs" : "way-roles"}>
      {roles.map((r, i) => (
        <div key={i}>
          <dt>{r.name}</dt>
          <dd>
            <span className="way-model">{r.model}</span>
            {r.effort && t("waySeparator")}
            {r.effort}
            {r.via && t("waySeparator")}
            {r.via}
            {r.note && !costs && (
              <span className="way-role-note">{r.note}</span>
            )}
          </dd>
          {costs && <dd className="way-cost">{r.cost}</dd>}
        </div>
      ))}
    </dl>
  );
}

// WayDetail is what guards the work and who does it. A build on one model
// shows no ladder: its review runs when the owner asks, which the session's
// facts do not tell.
function WayDetail({ view }: { view: WayView }) {
  const { t } = useTranslation("shell");
  const oneModel = view.way === "planned";
  const steps = [
    { key: "plan", label: t("wayPlan"), done: view.ladder.plan },
    {
      key: "check",
      label: t("wayCheck"),
      done: view.ladder.check,
      note: view.checkWhere,
    },
    {
      key: "review",
      label: t("wayReview"),
      done: view.ladder.review,
      note: view.ladder.review ? t("wayReviewWho") : undefined,
    },
  ];
  return (
    <>
      <div className="way-title">{view.line}</div>
      <div className="way-text">{view.text}</div>
      {!oneModel && (
        <ul className="way-ladder">
          {steps.map((s) => (
            <li key={s.key} className={s.done ? "done" : undefined}>
              <span className="way-mark" aria-hidden="true">
                {s.done ? "✓" : "–"}
              </span>
              <span className="sr-only">
                {t(s.done ? "wayYes" : "wayNo")}:{" "}
              </span>
              <span>{s.label}</span>
              {s.note && <span className="way-note">{s.note}</span>}
            </li>
          ))}
        </ul>
      )}
      {view.roles.length > 0 && (
        <>
          <div className="way-roles-lbl">{t("wayRoles")}</div>
          <WayRoles roles={view.roles} />
        </>
      )}
    </>
  );
}

// WayMeta is the way's line in the recap's meta. Beside the stream
// (popover) a click opens the detail floating left over the stream;
// Escape or a click outside closes it. In the narrow line's panel (inline)
// a tap folds it out below, no hover there.
export function WayMeta({
  view,
  inline = false,
}: {
  view: WayView;
  inline?: boolean;
}) {
  const [open, setOpen] = useState(false);
  const wrap = useRef<HTMLDivElement>(null);
  const button = useRef<HTMLButtonElement>(null);
  const id = useId();
  const onKeyDown = useFloatingClose(wrap, button, open && !inline, setOpen);
  return (
    <div
      className={inline ? "recap-way inline" : "recap-way"}
      ref={wrap}
      onKeyDown={onKeyDown}
    >
      <button
        ref={button}
        type="button"
        className="way-btn"
        aria-expanded={open}
        aria-controls={id}
        onClick={() => setOpen((o) => !o)}
      >
        {view.line}
        {inline && <span className="chev" aria-hidden="true" />}
      </button>
      {open && (
        <div
          id={id}
          className={inline ? "way-detail" : "way-pop"}
          role="group"
          aria-label={view.line}
        >
          <WayDetail view={view} />
        </div>
      )}
    </div>
  );
}
