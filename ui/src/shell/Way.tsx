import { useEffect, useId, useRef, useState, type KeyboardEvent } from "react";
import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  Composition,
  Provider,
  SessionSummary,
} from "../api/types.gen";
import { anyModelLabel, modelLabel } from "../composer/catalog";
import { ORCHESTRATED, useAgentName } from "./agents";
import { useEscapeClose } from "./useEscapeClose";
import { compositionShortKey, ladderOf, wayOf, type Way } from "./wayOf";

// WayRole is a line of the way's roles: who works, on which model, and how.
interface WayRole {
  name: string;
  model: string;
  via?: string;
  note?: string;
  // What it cost, ready to show; only where the host knows (the factory).
  cost?: string;
}

// WayCosts gives the roles of a composition their costs, in their order, and
// what the spec sessions (specWriter) and what no role covers (other) cost, if
// anything.
export type WayCosts = (roles: readonly { name: string; model: string }[]) => {
  roles: string[];
  other?: string;
  specWriter?: { cost: string; model?: string };
};

// WayView is a session's way as the recap's meta line shows it, its words
// ready: the line ("Reviewed · DeepSeek"), a sentence, the ladder of what
// guards the work and the roles with their models.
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
  >
> = {
  orchestrator: "wayRoleOrchestrator",
  implementer: "wayRoleImplementer",
  "plan-reviewer": "wayRolePlanReviewer",
  "code-reviewer": "wayRoleCodeReview",
  "acceptance-reviewer": "wayRoleAcceptance",
  Explore: "wayRoleExplore",
};

// compositionIn is the composition with that id and the provider that
// lists it, available or not.
function compositionIn(
  catalog: AgentCatalog | undefined,
  id: string,
): { provider: Provider; composition: Composition } | undefined {
  for (const p of catalog?.providers ?? []) {
    const c = p.compositions?.find((x) => x.id === id);
    if (c) return { provider: p.provider, composition: c };
  }
  return undefined;
}

// useWayView is the session's way, its words and roles from the catalog;
// undefined for a session another one started and for an ad hoc one: its
// model stands under the composer, the line would only repeat it (owner
// decision). costs: an orchestrated
// build's roles carry what they cost.
export function useWayView(
  session: SessionSummary,
  catalog: AgentCatalog | undefined,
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
    const found = compositionIn(catalog, session.composition || ORCHESTRATED);
    const listed = found
      ? [found.composition.orchestrator, ...found.composition.subagents]
      : [{ name: "orchestrator", model: session.model }];
    const spent = costs?.(listed);
    roles = found
      ? [found.composition.orchestrator, ...found.composition.subagents].map(
          (r, i) => {
            const key = roleKeys[r.name];
            return {
              name: key ? t(key) : r.name,
              // The orchestrator is the session itself: the model it runs
              // on, whatever the composition names now.
              model:
                i === 0
                  ? own
                  : r.provider
                    ? modelLabel(catalog, r.provider, r.model)
                    : anyModelLabel(catalog, r.model),
              via:
                i === 0 || r.session
                  ? agentName(r.provider ?? found.provider)
                  : t("waySubagent"),
              note: r.session ? t("wayOwnSession") : undefined,
              cost: spent?.roles[i],
            };
          },
        )
      : [
          {
            name: t("wayRoleOrchestrator"),
            model: own,
            via: agentName(session.provider),
            cost: spent?.roles[0],
          },
        ];
    if (spent?.specWriter !== undefined) {
      const { cost, model } = spent.specWriter;
      roles.push({
        name: t("wayRoleSpecWriter"),
        model: model ? anyModelLabel(catalog, model) : t("waySpecSession"),
        via: model ? t("waySpecSession") : undefined,
        cost,
      });
    }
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
      <div className="way-roles-lbl">{t("wayRoles")}</div>
      <WayRoles roles={view.roles} />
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
  const floating = open && !inline;
  useEffect(() => {
    if (!floating) return;
    const onDown = (e: MouseEvent) => {
      if (!wrap.current?.contains(e.target as Node)) setOpen(false);
    };
    document.addEventListener("mousedown", onDown);
    return () => document.removeEventListener("mousedown", onDown);
  }, [floating]);
  useEscapeClose(
    wrap,
    floating
      ? () => {
          setOpen(false);
          button.current?.focus();
        }
      : undefined,
  );
  const onKeyDown = (e: KeyboardEvent<HTMLDivElement>) => {
    if (!floating || e.key !== "Escape") return;
    e.preventDefault();
    e.stopPropagation();
    setOpen(false);
    button.current?.focus();
  };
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
