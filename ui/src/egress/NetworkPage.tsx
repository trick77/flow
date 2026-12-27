import {
  Fragment,
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import {
  answerEgressAsk,
  checkEgress,
  createEgressAllowance,
  createEgressRule,
  deleteEgressRule,
  endEgressAllowance,
  errorCode,
  getEgress,
  getEgressUnapproved,
  listEgressAllowances,
  listEgressLog,
  listEgressRules,
  markEgressSeen,
  setEgressMode,
} from "../api";
import type {
  EgressAllowance,
  EgressAnswerKind,
  EgressAsk,
  EgressLogEntry,
  EgressMode,
  EgressOverview,
  EgressResult,
  EgressRule,
  EgressState,
  EgressUnapproved,
  EgressVerdict,
  ErrorCode,
  Project,
} from "../api/types.gen";
import { formatDateTime, formatNumber, formatTime } from "../i18n/format";
import { Page } from "../pages/Page";
import { Icon, readStored, Segment, writeStored } from "../shell";
import { panelId, tabId, Tabs } from "../usage/Tabs";
import "../usage/usage.css";
import { left } from "./AskBanner";
import "./egress.css";

type Tab = "allowed" | "blocked" | "unapproved" | "recent" | "builtin";
type T = ReturnType<typeof useTranslation<"egress">>["t"];
type NameOf = (id?: string) => string | undefined;

const statePill = {
  locked: "pill-ok",
  not_locked: "pill-sun",
  proxy_down: "pill-err",
  unknown: "pill-mute",
  off: "pill-mute",
} as const satisfies Record<EgressState, string>;

const stateText = {
  locked: "stateLocked",
  not_locked: "stateNotLocked",
  proxy_down: "stateProxyDown",
  unknown: "stateUnknown",
  off: "stateOff",
} as const satisfies Record<EgressState, string>;

const stateHint = {
  locked: "hintLocked",
  not_locked: "hintNotLocked",
  proxy_down: "hintProxyDown",
  unknown: "hintUnknown",
  off: "hintOff",
} as const satisfies Record<EgressState, string>;

const modes = ["off", "ask", "strict"] as const;

const modeText = {
  off: ["modeOff", "modeOffHint"],
  ask: ["modeAsk", "modeAskHint"],
  strict: ["modeStrict", "modeStrictHint"],
} as const satisfies Record<EgressMode, readonly [string, string]>;

const resultPill = {
  builtin: "pill-mute",
  allowed: "pill-ok",
  unlisted: "pill-cold",
  blocked: "pill-err",
  refused: "pill-err",
  waiting: "pill-sun",
} as const satisfies Record<EgressResult, string>;

const resultText = {
  builtin: "resultBuiltin",
  allowed: "resultAllowed",
  unlisted: "resultUnlisted",
  blocked: "resultBlocked",
  refused: "resultRefused",
  waiting: "resultWaiting",
} as const satisfies Record<EgressResult, string>;

interface Data {
  overview: EgressOverview;
  rules: EgressRule[];
  allowances: EgressAllowance[];
  log: EgressLogEntry[];
  unapproved: EgressUnapproved;
  // How far the browser's clock runs ahead of the server's (ms, negative:
  // behind), taken at the read.
  ahead: number;
}

// While a read still lists an allowance past its end, or fails, the next one
// comes after this.
const REREAD_MS = 60_000;

const keyOf = (e: { host: string; port: number }) => `${e.host}:${e.port}`;

const byLast = (a: EgressLogEntry, b: EgressLogEntry) =>
  Date.parse(b.lastSeen) - Date.parse(a.lastSeen);

// portsOf is what a rule's or an allowance's port covers: absent, 443 and 80.
const portsOf = (port?: number) => (port ? [port] : [443, 80]);

const portText = (t: T, port?: number) =>
  port ? t("port", { port }) : t("anyPort");

// Marks: the newest change on Allowed and Blocked this browser has shown, a
// server timestamp each ("": shown while empty), null before the first load.
// Server time stands against server time, the browser's clock is out of it.
type Marked = "allowed" | "blocked";
type Marks = Record<Marked, string | null>;

const STORAGE_KEY = "flow.network.shown";

const newer = (a: string, b: string) =>
  a !== "" && (b === "" || Date.parse(a) > Date.parse(b));
const newest = (times: string[]) =>
  times.reduce((a, b) => (newer(b, a) ? b : a), "");

function readMarks(): Marks {
  let kept: Partial<Record<Marked, unknown>> | null = null;
  try {
    kept = JSON.parse(readStored(STORAGE_KEY) ?? "null");
  } catch {
    // Not ours: as if never shown.
  }
  const mark = (v: unknown) =>
    typeof v === "string" && (v === "" || !Number.isNaN(Date.parse(v)))
      ? v
      : null;
  return { allowed: mark(kept?.allowed), blocked: mark(kept?.blocked) };
}

// storeMarks never sets a mark back: another window may have shown more.
function storeMarks(marks: Marks) {
  const kept = readMarks();
  const later = (a: string | null, b: string | null) =>
    a === null || (b !== null && newer(b, a)) ? b : a;
  writeStored(
    STORAGE_KEY,
    JSON.stringify({
      allowed: later(marks.allowed, kept.allowed),
      blocked: later(marks.blocked, kept.blocked),
    }),
  );
}

// advance is the marks after a render with latest: a tab without one takes
// what stands there now, the tab shown takes what it shows. The same object
// when nothing changes. before keeps the marks this visit began with: what is
// newer is marked in the lists.
interface Visit {
  before: Marks;
  shown: Marks;
}

function advance(
  v: Visit,
  latest: Record<Marked, string>,
  tab: Tab | null,
): Visit {
  let next = v;
  for (const k of ["allowed", "blocked"] as const) {
    const shown = next.shown[k];
    const before = next.before[k] ?? latest[k];
    const now =
      shown === null || (tab === k && newer(latest[k], shown))
        ? latest[k]
        : shown;
    if (now !== shown || before !== next.before[k]) {
      next = {
        before: { ...next.before, [k]: before },
        shown: { ...next.shown, [k]: now },
      };
    }
  }
  return next;
}

// endAllowance ends an hour's allowance; one that ended meanwhile is ended.
const endAllowance = (id: string) =>
  endEgressAllowance(id).catch((err: unknown) => {
    if (errorCode(err) !== "not_found") throw err;
  });

// NetworkPage is the sandbox's way out: in its head the lock's state and the
// mode for unknown hosts, below it the host lists. What no rule decided in the
// last 7 days (To decide: the open questions, what is new, the rest), what the
// sandbox may reach (Allowed, the hour's allowances on top), what it may not
// (Blocked, hosts and IPv4 networks, with Flow's own address), what it reached
// or tried (Activity) and what Flow allows without a rule (Built-in). One list
// for the whole sandbox: a project is only the one that asked first. The
// search above the tabs looks through all of them. rev changes with the app
// stream's network questions, descriptions and unseen hosts: each change reads
// the lists again. asks are the open questions, onAnswered takes one away. The
// page opens on To decide; shown in a visible window it marks its hosts seen.
export function NetworkPage({
  projects,
  asks = [],
  onAnswered,
  rev = 0,
  onBack,
}: {
  projects: Project[];
  asks?: EgressAsk[];
  onAnswered?: (id: string) => void;
  rev?: string | number;
  onBack?: () => void;
}) {
  const { t } = useTranslation("egress");
  const [data, setData] = useState<Data | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [tab, setTab] = useState<Tab>("unapproved");
  const [find, setFind] = useState("");
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);
  // The hosts a read brought as new since the page opened: they stay new for
  // this visit, also once the seen mark is past them.
  const [fresh, setFresh] = useState<ReadonlySet<string>>(new Set());
  const [visit, setVisit] = useState<Visit>(() => {
    const marks = readMarks();
    return { before: marks, shown: marks };
  });

  // Reads come in quick succession (egress.described, own changes): only
  // the newest one's answer counts, an older one never overwrites it.
  const generation = useRef(0);
  const load = useCallback(() => {
    const gen = ++generation.current;
    Promise.all([
      getEgress(),
      listEgressRules(),
      listEgressAllowances(),
      listEgressLog(),
      getEgressUnapproved(),
    ]).then(
      ([overview, rules, allowances, log, unapproved]) => {
        if (gen !== generation.current) return;
        // through is the server's time of this read.
        const ahead = Date.now() - Date.parse(unapproved.through);
        setData({ overview, rules, allowances, log, unapproved, ahead });
        setFresh((had) => {
          const add = unapproved.entries
            .filter((e) => e.new && !had.has(keyOf(e)))
            .map(keyOf);
          return add.length > 0 ? new Set([...had, ...add]) : had;
        });
        setError(null);
      },
      (err: unknown) => {
        if (gen === generation.current) setError(errorCode(err));
      },
    );
  }, []);
  useEffect(() => {
    load();
  }, [load, rev]);

  // An allowance ends without an event: at the nearest end, by the server's
  // clock, the page reads again. The row goes once a read lists it no more.
  const allowances = data?.allowances;
  const ahead = data?.ahead ?? 0;
  useEffect(() => {
    if (!allowances || allowances.length === 0) return;
    const now = Date.now() - ahead;
    const waits = allowances.map((a) => {
      const rest = Date.parse(a.until) - now;
      return rest > 0 ? rest : REREAD_MS;
    });
    let timer = 0;
    const reread = () => {
      load();
      timer = window.setTimeout(reread, REREAD_MS);
    };
    timer = window.setTimeout(reread, Math.min(...waits));
    return () => window.clearTimeout(timer);
  }, [allowances, ahead, load]);

  const q = find.trim().toLowerCase();
  const shownTab = q === "" ? tab : null;

  // To decide shown in a visible window marks what it shows seen: on opening
  // the tab, on a read that brought a newer mark, on the window turning
  // visible. Each mark is posted once; a failed post is tried again next time.
  const through = data?.unapproved.through;
  const posted = useRef<string | null>(null);
  useEffect(() => {
    if (shownTab !== "unapproved" || through === undefined) return;
    const mark = () => {
      if (document.visibilityState !== "visible") return;
      if (posted.current === through) return;
      posted.current = through;
      markEgressSeen(through).then(
        () => {},
        () => {
          if (posted.current === through) posted.current = null;
        },
      );
    };
    mark();
    document.addEventListener("visibilitychange", mark);
    return () => document.removeEventListener("visibilitychange", mark);
  }, [shownTab, through]);

  const allowed = data?.rules.filter((r) => r.verdict === "allow") ?? [];
  const blocked = data?.rules.filter((r) => r.verdict === "deny") ?? [];
  const latest = {
    allowed: newest([
      ...allowed.map((r) => r.createdAt),
      ...(allowances ?? []).map((a) => a.since),
    ]),
    blocked: newest(blocked.map((r) => r.createdAt)),
  };
  // Set while rendering: the dot never shows on the tab that is open.
  const marks = data ? advance(visit, latest, shownTab) : visit;
  if (marks !== visit) setVisit(marks);
  const { shown } = visit;
  useEffect(() => {
    if (shown.allowed !== null) storeMarks(shown);
  }, [shown]);

  const nameOf: NameOf = (id) =>
    id === undefined
      ? undefined
      : (projects.find((p) => p.id === id)?.name ?? id);

  // act runs one change and reads the lists again; a refusal says why, and
  // half a change may have gone through.
  const act = (call: () => Promise<unknown>, onDone?: () => void) => {
    setBusy(true);
    setActionError(null);
    call().then(
      () => {
        setBusy(false);
        onDone?.();
        load();
      },
      (err: unknown) => {
        setBusy(false);
        setActionError(t(errorCode(err), { ns: "errors" }));
        load();
      },
    );
  };

  if (!data) {
    return (
      <Page title={t("title")} lead={t("lead")} onBack={onBack}>
        {error ? (
          <div className="row-inline">
            <p className="page-error">{t("loadFailed")}</p>
            <button type="button" className="btn sm" onClick={load}>
              <Icon name="reload" />
              {t("retry")}
            </button>
          </div>
        ) : (
          <p className="page-note">{t("loading")}</p>
        )}
      </Page>
    );
  }

  const own = data.overview.own;
  const running = data.allowances;

  // To decide's groups: an open question's host stands under Waiting now only.
  const waiting = [...asks].sort(
    (a, b) => Date.parse(b.askedAt) - Date.parse(a.askedAt),
  );
  const asked = new Set(waiting.map(keyOf));
  const undecided = data.unapproved.entries
    .filter((e) => !asked.has(keyOf(e)))
    .sort(byLast);
  const news = undecided.filter((e) => fresh.has(keyOf(e)));
  const earlier = undecided.filter((e) => !fresh.has(keyOf(e)));
  // The ones past the read's cap stand in no list, yet count.
  const beyond = data.unapproved.total - data.unapproved.entries.length;

  const changed = (k: Marked) =>
    newer(latest[k], marks.shown[k] ?? latest[k]) ? t("tabChanged") : undefined;
  const tabs = [
    [
      "unapproved",
      t("tabUnapproved"),
      news.length > 0
        ? t("tabNew", { n: formatNumber(news.length) })
        : undefined,
      data.unapproved.total,
    ],
    [
      "allowed",
      t("tabAllowed"),
      changed("allowed"),
      allowed.length + running.length,
    ],
    [
      "blocked",
      t("tabBlocked"),
      changed("blocked"),
      blocked.length + own.length,
    ],
    ["recent", t("tabRecent")],
    ["builtin", t("tabBuiltin"), undefined, data.overview.builtin.length],
  ] as const;

  const onRule = (e: EgressLogEntry, verdict: EgressVerdict) =>
    act(() =>
      createEgressRule({
        pattern: e.host,
        port: e.port,
        verdict,
        ...(e.projectIds[0] ? { projectId: e.projectIds[0] } : {}),
      }),
    );
  const onHour = (e: EgressLogEntry) =>
    act(() => createEgressAllowance({ host: e.host, port: e.port }));
  const onRemove = (r: EgressRule) => act(() => deleteEgressRule(r.id));
  const onEnd = (a: EgressAllowance) => act(() => endAllowance(a.id));
  const onAlways = (a: EgressAllowance, projectId?: string) =>
    act(async () => {
      await createEgressRule({
        pattern: a.host,
        verdict: "allow",
        ...(a.port ? { port: a.port } : {}),
        ...(projectId ? { projectId } : {}),
      });
      await endAllowance(a.id);
    });

  const ruleList = (k: Marked) => (
    <RuleTable
      rules={k === "allowed" ? allowed : blocked}
      own={k === "blocked" ? own : []}
      hours={k === "allowed" ? running : []}
      ahead={data.ahead}
      log={data.log}
      since={marks.before[k] ?? latest[k]}
      empty={t(k === "allowed" ? "emptyAllowed" : "emptyBlocked")}
      nameOf={nameOf}
      busy={busy}
      onRemove={onRemove}
      onAlways={onAlways}
      onEnd={onEnd}
    />
  );

  return (
    <Page title={t("title")} lead={t("lead")} onBack={onBack}>
      <Head
        o={data.overview}
        onOverview={(overview) => {
          setData((d) => (d ? { ...d, overview } : d));
          // A read under way began before it: a new one takes its place.
          load();
        }}
      />
      <div className="eg-find">
        <Icon name="search" />
        <input
          className="input"
          type="search"
          autoComplete="off"
          placeholder={t("find")}
          aria-label={t("find")}
          value={find}
          onChange={(e) => {
            setFind(e.target.value);
            setActionError(null);
          }}
        />
      </div>
      {q !== "" ? (
        <div className="eg-panel">
          {actionError && <p className="page-error">{actionError}</p>}
          <FoundTable
            found={standings(t, data, running, nameOf).filter((f) =>
              f.texts.some((s) => s.toLowerCase().includes(q)),
            )}
            fresh={fresh}
            ahead={data.ahead}
            nameOf={nameOf}
            busy={busy}
            onClear={() => setFind("")}
            onRule={onRule}
            onHour={onHour}
            onRemove={onRemove}
            onAlways={onAlways}
            onEnd={onEnd}
          />
        </div>
      ) : (
        <>
          <div className="eg-tabs">
            <Tabs
              label={t("tabs")}
              idBase="eg"
              tabs={tabs}
              value={tab}
              onChange={(v) => {
                setTab(v);
                setActionError(null);
              }}
            />
          </div>
          <div
            id={panelId("eg")}
            role="tabpanel"
            aria-labelledby={tabId("eg", tab)}
            className="eg-panel"
          >
            {actionError && <p className="page-error">{actionError}</p>}
            {(tab === "allowed" || tab === "blocked") &&
              data.overview.merge
                .filter(
                  (m) => m.verdict === (tab === "allowed" ? "allow" : "deny"),
                )
                .map((m) => (
                  <div key={`${m.pattern}:${m.port ?? 0}`} className="eg-merge">
                    <span>
                      {t("mergeLine", {
                        count: m.count,
                        n: formatNumber(m.count),
                      })}{" "}
                      <code className="eg-host">{m.pattern}</code>
                      {m.port ? ` (${t("port", { port: m.port })})` : ""}
                    </span>
                    <button
                      type="button"
                      className="btn sm"
                      disabled={busy}
                      onClick={() =>
                        act(() =>
                          createEgressRule({
                            pattern: m.pattern,
                            verdict: m.verdict,
                            ...(m.port ? { port: m.port } : {}),
                          }),
                        )
                      }
                    >
                      {t("merge")}
                    </button>
                  </div>
                ))}
            {(tab === "allowed" || tab === "blocked") && (
              <>
                {ruleList(tab)}
                <AddRule
                  key={tab}
                  verdict={tab === "allowed" ? "allow" : "deny"}
                  busy={busy}
                  onAdd={(pattern, port, done) =>
                    act(
                      () =>
                        createEgressRule({
                          pattern,
                          verdict: tab === "allowed" ? "allow" : "deny",
                          ...(port ? { port } : {}),
                        }),
                      done,
                    )
                  }
                />
              </>
            )}
            {tab === "unapproved" && (
              <>
                <p className="eg-note">{t("decideNote")}</p>
                <HostTable
                  resultHead={t("decideResult")}
                  waiting={
                    waiting.length > 0 && (
                      <WaitingRows
                        asks={waiting}
                        entries={data.unapproved.entries}
                        nameOf={nameOf}
                        busy={busy}
                        onAnswer={(ask, kind) =>
                          act(
                            () => answerEgressAsk(ask.id, kind),
                            () => onAnswered?.(ask.id),
                          )
                        }
                      />
                    )
                  }
                  groups={[
                    {
                      id: "new",
                      title: t("groupNew"),
                      count: news.length,
                      entries: news,
                      fresh: true,
                    },
                    {
                      id: "earlier",
                      title: t("groupEarlier"),
                      count: earlier.length + beyond,
                      entries: earlier,
                    },
                  ]}
                  empty={t("emptyUnapproved")}
                  nameOf={nameOf}
                  busy={busy}
                  onRule={onRule}
                  onHour={onHour}
                  onPattern={(pattern, port, projectId) =>
                    act(() =>
                      createEgressRule({
                        pattern,
                        port,
                        verdict: "allow",
                        ...(projectId ? { projectId } : {}),
                      }),
                    )
                  }
                />
                {beyond > 0 && (
                  <p className="eg-note">
                    {t("unapprovedCapped", {
                      shown: formatNumber(data.unapproved.entries.length),
                      total: formatNumber(data.unapproved.total),
                    })}
                  </p>
                )}
              </>
            )}
            {tab === "recent" && (
              <>
                <HostTable
                  resultHead={t("recentResult")}
                  groups={[{ id: "all", entries: data.log }]}
                  empty={t("emptyRecent")}
                  nameOf={nameOf}
                  busy={busy}
                  onRule={onRule}
                />
                <p className="eg-note">{t("recentNote")}</p>
              </>
            )}
            {tab === "builtin" && (
              <>
                <p className="eg-note">{t("builtinNote")}</p>
                <ul className="eg-list">
                  {data.overview.builtin.map((b) => (
                    <li key={b.pattern} className="eg-row">
                      <code className="eg-host">{b.pattern}</code>
                      <span className="eg-row-text">
                        <span className="eg-why">{b.why}</span>
                        {b.description && (
                          <span className="eg-what">{b.description}</span>
                        )}
                      </span>
                    </li>
                  ))}
                </ul>
              </>
            )}
          </div>
        </>
      )}
    </Page>
  );
}

// Head is the lock's state with when it was checked, Check now (with the
// switch on: it asks the sandbox at once) and the mode for unknown hosts with
// the selected one's hint. Both answer with an overview, handed to onOverview;
// after a failure the last one stays shown.
function Head({
  o,
  onOverview,
}: {
  o: EgressOverview;
  onOverview: (o: EgressOverview) => void;
}) {
  const { t } = useTranslation("egress");
  const [checking, setChecking] = useState(false);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const [saving, setSaving] = useState(false);
  const [modeError, setModeError] = useState(false);
  const check = () => {
    setChecking(true);
    setFailed(null);
    checkEgress().then(
      (v) => {
        setChecking(false);
        onOverview(v);
      },
      (err: unknown) => {
        setChecking(false);
        setFailed(errorCode(err));
      },
    );
  };
  const pick = (m: EgressMode) => {
    if (m === o.mode || saving) return;
    setSaving(true);
    setModeError(false);
    setEgressMode(m).then(
      (v) => {
        setSaving(false);
        onOverview(v);
      },
      () => {
        setSaving(false);
        setModeError(true);
      },
    );
  };
  const hint = t(stateHint[o.state], { reason: o.reason ?? t("none") });
  const locked = o.state === "locked";
  return (
    <div className="eg-head">
      <div className="eg-status">
        <div>
          <span className="eg-k">{t("lock")}</span>
          <span
            className={`label-pill ${statePill[o.state]}`}
            title={locked ? hint : undefined}
          >
            {t(stateText[o.state])}
          </span>
          {o.checkedAt && (
            <span>
              {t("checked", { time: formatDateTime(new Date(o.checkedAt)) })}
            </span>
          )}
          {o.enabled && (
            <button
              type="button"
              className="btn sm ghost"
              aria-busy={checking || undefined}
              disabled={checking}
              onClick={check}
            >
              <Icon name="reload" />
              {t(checking ? "checking" : "checkNow")}
            </button>
          )}
        </div>
        <div aria-busy={saving || undefined}>
          <span className="eg-k" aria-hidden="true">
            {t("unknownHosts")}
          </span>
          <Segment
            label={t("unknownHosts")}
            options={modes.map((m) => [m, t(modeText[m][0])] as const)}
            value={o.mode}
            onChange={pick}
          />
        </div>
      </div>
      {!locked && <p className="eg-hint warn">{hint}</p>}
      {failed && (
        <p className="page-error">
          {t("checkFailed", { reason: t(failed, { ns: "errors" }) })}
        </p>
      )}
      {modeError && <p className="page-error">{t("modeFailed")}</p>}
      <p className="eg-hint">{t(modeText[o.mode][1])}</p>
      <p className="eg-hint">
        {t("today", {
          connections: formatNumber(o.today.connections),
          blocked: formatNumber(o.today.blocked),
          waiting: formatNumber(o.today.waiting),
        })}
      </p>
    </div>
  );
}

// useClock is the browser's time through read, taken again every second; a
// render only when what it reads changes.
function useClock<V extends string | number>(read: (now: number) => V): V {
  const [value, setValue] = useState(() => read(Date.now()));
  const latest = useRef(read);
  useEffect(() => {
    latest.current = read;
  });
  useEffect(() => {
    const timer = window.setInterval(
      () => setValue(latest.current(Date.now())),
      1000,
    );
    return () => window.clearInterval(timer);
  }, []);
  return value;
}

// AskLeft is the time a question stays open, as the banner counts it.
function AskLeft({ at }: { at: string }) {
  const { t } = useTranslation("egress");
  const time = useClock((now) => left(at, now));
  return <span className="eg-left">{t("left", { time })}</span>;
}

// MinutesLeft is the minutes until until by the server's clock (ahead: how far
// the browser's runs ahead of it), the one begun counted. Mount it per end
// (key).
function MinutesLeft({ until, ahead }: { until: string; ahead: number }) {
  const { t } = useTranslation("egress");
  const n = useClock((now) =>
    Math.max(0, Math.ceil((Date.parse(until) - (now - ahead)) / 60_000)),
  );
  return <>{t("minutesLeft", { n: formatNumber(n) })}</>;
}

// GroupRow is a group's heading inside a table.
function GroupRow({
  title,
  count,
  span,
  children,
}: {
  title: string;
  count?: number;
  span: number;
  children?: ReactNode;
}) {
  return (
    <tr className="eg-group">
      <th colSpan={span} scope="colgroup">
        {title}
        {count !== undefined && <>&ensp;·&ensp;{formatNumber(count)}</>}
        {children && <span className="eg-group-note">{children}</span>}
      </th>
    </tr>
  );
}

function NewChip() {
  const { t } = useTranslation("egress");
  return <span className="label-pill pill-new eg-kind">{t("new")}</span>;
}

// ConfirmRemove asks before a rule goes: Remove, or Unblock for a block.
function ConfirmRemove({
  rule,
  busy,
  onRemove,
  onClose,
}: {
  rule: EgressRule;
  busy: boolean;
  onRemove: (r: EgressRule) => void;
  onClose: () => void;
}) {
  const { t } = useTranslation("egress");
  const deny = rule.verdict === "deny";
  return (
    <div className="confirm" role="alertdialog" aria-label={rule.pattern}>
      {t(deny ? "confirmUnblock" : "confirmRemove", { host: rule.pattern })}
      <div className="row-inline">
        <button
          type="button"
          className="btn sm danger"
          disabled={busy}
          onClick={() => {
            onClose();
            onRemove(rule);
          }}
        >
          {t(deny ? "unblock" : "remove")}
        </button>
        <button type="button" className="btn sm ghost" onClick={onClose}>
          {t("cancel")}
        </button>
      </div>
    </div>
  );
}

function RemoveButton({
  rule,
  busy,
  onAsk,
}: {
  rule: EgressRule;
  busy: boolean;
  onAsk: () => void;
}) {
  const { t } = useTranslation("egress");
  const deny = rule.verdict === "deny";
  return (
    <button
      type="button"
      className="btn sm ghost"
      disabled={busy}
      aria-label={t(deny ? "unblockLabel" : "removeLabel", {
        host: rule.pattern,
      })}
      onClick={onAsk}
    >
      {t(deny ? "unblock" : "remove")}
    </button>
  );
}

type OnAlways = (a: EgressAllowance, projectId?: string) => void;
type OnEnd = (a: EgressAllowance) => void;

function HourActions({
  allowance,
  projectId,
  busy,
  onAlways,
  onEnd,
}: {
  allowance: EgressAllowance;
  projectId?: string;
  busy: boolean;
  onAlways: OnAlways;
  onEnd: OnEnd;
}) {
  const { t } = useTranslation("egress");
  return (
    <>
      <button
        type="button"
        className="btn sm"
        disabled={busy}
        onClick={() => onAlways(allowance, projectId)}
      >
        {t("allowAlways")}
      </button>
      <button
        type="button"
        className="btn sm ghost"
        disabled={busy}
        onClick={() => onEnd(allowance)}
      >
        {t("endNow")}
      </button>
    </>
  );
}

type OnRule = (e: EgressLogEntry, verdict: EgressVerdict) => void;

// EntryActions decide a logged host: Allow and Block where it is not already
// so by a rule, Allow 1 h with onHour. An address or a single-label name gets
// none: no rule can name it.
function EntryActions({
  e,
  busy,
  onRule,
  onHour,
}: {
  e: EgressLogEntry;
  busy: boolean;
  onRule: OnRule;
  onHour?: (e: EgressLogEntry) => void;
}) {
  const { t } = useTranslation("egress");
  if (!e.ruleable || e.result === "builtin") return null;
  return (
    <>
      {e.result !== "allowed" && (
        <button
          type="button"
          className="btn sm"
          disabled={busy}
          onClick={() => onRule(e, "allow")}
        >
          {t("allow")}
        </button>
      )}
      {e.result !== "allowed" && onHour && (
        <button
          type="button"
          className="btn sm ghost"
          disabled={busy}
          onClick={() => onHour(e)}
        >
          {t("allowHour")}
        </button>
      )}
      {e.result !== "blocked" && (
        <button
          type="button"
          className="btn sm ghost"
          disabled={busy}
          onClick={() => onRule(e, "deny")}
        >
          {t("block")}
        </button>
      )}
    </>
  );
}

// RuleTable is one verdict's rules: host (or address) with its port, the
// project that asked first, the last use, and Remove (Unblock) behind a
// confirm. Flow's own addresses head the blocked list, read-only; the hosts
// allowed for an hour (hours) the allowed one, with what the log knows of
// them. Newer than since is marked.
function RuleTable({
  rules,
  own,
  hours,
  ahead,
  log,
  since,
  empty,
  nameOf,
  busy,
  onRemove,
  onAlways,
  onEnd,
}: {
  rules: EgressRule[];
  own: EgressOverview["own"];
  hours: EgressAllowance[];
  ahead: number;
  log: EgressLogEntry[];
  since: string;
  empty: string;
  nameOf: NameOf;
  busy: boolean;
  onRemove: (r: EgressRule) => void;
  onAlways: OnAlways;
  onEnd: OnEnd;
}) {
  const { t } = useTranslation("egress");
  const [asking, setAsking] = useState<string | null>(null);
  if (rules.length === 0 && own.length === 0 && hours.length === 0) {
    return <p className="page-note">{empty}</p>;
  }
  return (
    <table className="eg-table">
      <thead>
        <tr>
          <th scope="col">
            {t("colHost")}&ensp;·&ensp;{t("colHostWhole")}
          </th>
          <th scope="col">{t("colFirst")}</th>
          <th scope="col">{t("colUsed")}</th>
          <th scope="col" aria-label={t("recentActions")} />
        </tr>
      </thead>
      <tbody>
        {hours.length > 0 && (
          <GroupRow title={t("groupHour")} count={hours.length} span={4}>
            {t("hourNote")}
          </GroupRow>
        )}
        {hours.map((a) => {
          const seen = log
            .filter(
              (e) => e.host === a.host && portsOf(a.port).includes(e.port),
            )
            .sort(byLast);
          const from = projectNames(seen, nameOf);
          const used = seen.find(
            (e) => Date.parse(e.lastSeen) >= Date.parse(a.since),
          );
          return (
            <tr
              key={a.id}
              className={newer(a.since, since) ? "is-new" : undefined}
            >
              <td>
                <code className="eg-host">{a.host}</code>
                <span className="label-pill pill-sun eg-kind">
                  {t("hourUntil", { time: formatTime(new Date(a.until)) })}
                  &ensp;·&ensp;
                  <MinutesLeft key={a.until} until={a.until} ahead={ahead} />
                </span>
                {a.description && (
                  <span className="eg-sub eg-what">{a.description}</span>
                )}
                <span className="eg-sub">{portText(t, a.port)}</span>
              </td>
              <td>{from.length > 0 ? from.join(", ") : t("none")}</td>
              <td className="when">
                {used ? formatDateTime(new Date(used.lastSeen)) : t("never")}
              </td>
              <td className="eg-acts">
                <HourActions
                  allowance={a}
                  projectId={seen[0]?.projectIds[0]}
                  busy={busy}
                  onAlways={onAlways}
                  onEnd={onEnd}
                />
              </td>
            </tr>
          );
        })}
        {hours.length > 0 && rules.length > 0 && (
          <GroupRow title={t("groupAlways")} count={rules.length} span={4} />
        )}
        {own.map((a) => (
          <tr key={`own-${a.name}-${a.address}`}>
            <td>
              <code className="eg-host">{a.address}</code>
              <span className="label-pill pill-mute eg-kind">
                {t("address")}
              </span>
              <span className="eg-sub">{t("ownFrom", { name: a.name })}</span>
            </td>
            <td>{t("none")}</td>
            <td>{t("none")}</td>
            <td />
          </tr>
        ))}
        {rules.map((r) => {
          const confirming = asking === r.id;
          const fresh = newer(r.createdAt, since);
          return (
            <tr key={r.id} className={fresh ? "is-new" : undefined}>
              <td>
                <code className="eg-host">{r.pattern}</code>
                {r.kind === "net" && (
                  <span className="label-pill pill-mute eg-kind">
                    {t("address")}
                  </span>
                )}
                {fresh && <NewChip />}
                {r.description && (
                  <span className="eg-sub eg-what">{r.description}</span>
                )}
                <span className="eg-sub">
                  {r.kind === "net" ? t("everyPort") : portText(t, r.port)}
                </span>
                {confirming && (
                  <ConfirmRemove
                    rule={r}
                    busy={busy}
                    onRemove={onRemove}
                    onClose={() => setAsking(null)}
                  />
                )}
              </td>
              <td>
                <FirstAsker rule={r} nameOf={nameOf} />
              </td>
              <td className="when">
                {r.lastUsed ? formatDateTime(new Date(r.lastUsed)) : t("never")}
              </td>
              <td className="eg-acts">
                {!confirming && (
                  <RemoveButton
                    rule={r}
                    busy={busy}
                    onAsk={() => setAsking(r.id)}
                  />
                )}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
  );
}

// FirstAsker is the project a rule's question came from, or how the rule came
// about without one.
function FirstAsker({ rule, nameOf }: { rule: EgressRule; nameOf: NameOf }) {
  const { t } = useTranslation("egress");
  return (
    nameOf(rule.projectId) ?? (
      <span className="eg-sub">
        {t(rule.asked ? "howAskedSandbox" : "howByHand")}
      </span>
    )
  );
}

// looksIPv6 is a pattern the proxy could never refuse: it dials IPv4 only.
const looksIPv6 = (s: string) => /^[0-9a-f:]*:[0-9a-f:]*(\/\d+)?$/i.test(s);

// AddRule adds a host by hand: a host, *.domain or label glob with an optional port; the
// blocked list also takes an IPv4 address or network.
function AddRule({
  verdict,
  busy,
  onAdd,
}: {
  verdict: EgressVerdict;
  busy: boolean;
  onAdd: (pattern: string, port: number, done: () => void) => void;
}) {
  const { t } = useTranslation("egress");
  const [pattern, setPattern] = useState("");
  const [port, setPort] = useState("");
  const [invalid, setInvalid] = useState<string | null>(null);
  const deny = verdict === "deny";
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const p = pattern.trim();
    if (p === "") return;
    if (looksIPv6(p)) {
      setInvalid(t("ipv6"));
      return;
    }
    const n = port.trim() === "" ? 0 : Number(port);
    if (!Number.isInteger(n) || n < 0 || n > 65535) {
      setInvalid(t("invalidPattern"));
      return;
    }
    setInvalid(null);
    onAdd(p, n, () => {
      setPattern("");
      setPort("");
    });
  };
  return (
    <form className="eg-add" onSubmit={submit}>
      <div className="eg-add-row">
        <input
          className="input"
          aria-label={t("addHost")}
          placeholder={t(deny ? "addBlockPlaceholder" : "addAllowPlaceholder")}
          aria-invalid={invalid !== null}
          value={pattern}
          onChange={(e) => {
            setPattern(e.target.value);
            setInvalid(null);
          }}
        />
        <input
          className="input eg-port"
          aria-label={t("addPort")}
          placeholder={t("addPortPlaceholder")}
          inputMode="numeric"
          value={port}
          onChange={(e) => setPort(e.target.value)}
        />
        <button
          type="submit"
          className={`btn sm ${deny ? "danger" : "primary"}`}
          disabled={busy || pattern.trim() === ""}
        >
          {t(deny ? "block" : "allow")}
        </button>
      </div>
      {invalid && <p className="page-error">{invalid}</p>}
      <p className="eg-note">{t(deny ? "addBlockHint" : "addHint")}</p>
    </form>
  );
}

// projectNames are the projects the entries were seen from, each once.
const projectNames = (entries: EgressLogEntry[], nameOf: NameOf): string[] => [
  ...new Set(
    entries
      .flatMap((e) => e.projectIds.map((id) => nameOf(id)))
      .filter((n): n is string => n !== undefined),
  ),
];

// WaitingRows are the open questions, answered as in the banner: the pattern
// first when the question carries one. entries is what the log knows of their
// hosts.
function WaitingRows({
  asks,
  entries,
  nameOf,
  busy,
  onAnswer,
}: {
  asks: EgressAsk[];
  entries: EgressLogEntry[];
  nameOf: NameOf;
  busy: boolean;
  onAnswer: (ask: EgressAsk, kind: EgressAnswerKind) => void;
}) {
  const { t } = useTranslation("egress");
  return (
    <>
      <GroupRow title={t("groupWaiting")} span={6} />
      {asks.map((ask) => {
        const e = entries.find((x) => keyOf(x) === keyOf(ask));
        const what = ask.description ?? e?.description;
        const button = (kind: EgressAnswerKind, tone: string, text: string) => (
          <button
            type="button"
            className={`btn sm${tone}`}
            disabled={busy}
            onClick={() => onAnswer(ask, kind)}
          >
            {text}
          </button>
        );
        return (
          <tr key={ask.id} className="is-waiting">
            <td>
              <code className="eg-host">{ask.host}</code>
              {what && <span className="eg-sub eg-what">{what}</span>}
              <span className="eg-sub">{t("port", { port: ask.port })}</span>
            </td>
            <td>
              <span className={`label-pill ${resultPill.waiting}`}>
                {t(resultText.waiting)}
              </span>
              <AskLeft at={ask.expiresAt} />
            </td>
            <td>
              {ask.projectName || nameOf(ask.projectId) || t("fromUnknown")}
            </td>
            <td className="num">{e ? formatNumber(e.count) : t("none")}</td>
            <td className="when">{formatDateTime(new Date(ask.askedAt))}</td>
            <td className="eg-acts">
              {ask.pattern &&
                button(
                  "pattern",
                  " primary",
                  t("alwaysPattern", { pattern: ask.pattern }),
                )}
              {ask.pattern
                ? button("always", "", t("onlyHost"))
                : button("always", " primary", t("always"))}
              {button("hour", "", t("hour"))}
              {button("block", " danger", t("answerBlock"))}
            </td>
          </tr>
        );
      })}
    </>
  );
}

interface HostGroup {
  id: string;
  title?: string;
  count?: number;
  entries: EgressLogEntry[];
  // fresh: its rows are new since the last visit.
  fresh?: boolean;
}

// HostTable is hosts of the last 7 days with their result, in groups (an
// empty one is left out) under the waiting questions' rows. With onPattern the
// generated names of a group sharing a pattern and port stand as one row where
// their first entry stood (its Allow stores the pattern), opened to their host
// rows below it; a lone name stays a host row.
function HostTable({
  resultHead,
  waiting,
  groups,
  empty,
  nameOf,
  busy,
  onRule,
  onHour,
  onPattern,
}: {
  resultHead: string;
  waiting?: ReactNode;
  groups: HostGroup[];
  empty: string;
  nameOf: NameOf;
  busy: boolean;
  onRule: OnRule;
  onHour?: (e: EgressLogEntry) => void;
  onPattern?: (pattern: string, port: number, projectId?: string) => void;
}) {
  const { t } = useTranslation("egress");
  const [open, setOpen] = useState<Record<string, boolean>>({});

  const entryRow = (e: EgressLogEntry, fresh?: boolean, indented?: boolean) => (
    <tr
      key={keyOf(e)}
      className={
        [fresh && "is-new", indented && "eg-grouped"]
          .filter(Boolean)
          .join(" ") || undefined
      }
    >
      <td>
        <code className="eg-host">{e.host}</code>
        {fresh && !indented && <NewChip />}
        {e.description && (
          <span className="eg-sub eg-what">{e.description}</span>
        )}
        <span className="eg-sub">{t("port", { port: e.port })}</span>
      </td>
      <td>
        <span className={`label-pill ${resultPill[e.result]}`}>
          {t(resultText[e.result])}
        </span>
      </td>
      <td>
        {e.projectIds.length > 0
          ? e.projectIds.map((id) => nameOf(id)).join(", ")
          : t("fromUnknown")}
      </td>
      <td className="num">{formatNumber(e.count)}</td>
      <td className="when">{formatDateTime(new Date(e.lastSeen))}</td>
      <td className="eg-acts">
        <EntryActions e={e} busy={busy} onRule={onRule} onHour={onHour} />
      </td>
    </tr>
  );

  // patternRow is one pattern's hosts: the pattern's row (its toggle, the
  // count, the union of their projects, the sum and the newest) and, once
  // opened, the host rows. The result pill shows when they all share one
  // result. Allow takes the pattern, the one project every host names included.
  const patternRow = (
    id: string,
    entries: EgressLogEntry[],
    fresh?: boolean,
  ) => {
    const pattern = entries[0].pattern ?? "";
    const shown = open[id] === true;
    const results = new Set(entries.map((e) => e.result));
    const one = results.size === 1 ? entries[0].result : undefined;
    const from = projectNames(entries, nameOf);
    const count = entries.reduce((n, e) => n + e.count, 0);
    const last = entries.reduce((a, b) =>
      a.lastSeen >= b.lastSeen ? a : b,
    ).lastSeen;
    const first = entries[0].projectIds;
    const project =
      first.length === 1 &&
      entries.every(
        (e) => e.projectIds.length === 1 && e.projectIds[0] === first[0],
      )
        ? first[0]
        : undefined;
    return (
      <Fragment key={id}>
        <tr className={fresh ? "is-new" : undefined}>
          <td>
            <button
              type="button"
              className="eg-fold"
              aria-expanded={shown}
              aria-label={t(shown ? "groupHide" : "groupShow", { pattern })}
              onClick={() => setOpen((o) => ({ ...o, [id]: !o[id] }))}
            >
              <span className="chev" />
            </button>
            <code className="eg-host">{pattern}</code>
            {fresh && <NewChip />}
            <span className="eg-sub">
              {t("groupHosts", {
                count: entries.length,
                n: formatNumber(entries.length),
              })}
            </span>
            <span className="eg-sub">
              {t("port", { port: entries[0].port })}
            </span>
          </td>
          <td>
            {one && (
              <span className={`label-pill ${resultPill[one]}`}>
                {t(resultText[one])}
              </span>
            )}
          </td>
          <td>{from.length > 0 ? from.join(", ") : t("fromUnknown")}</td>
          <td className="num">{formatNumber(count)}</td>
          <td className="when">{formatDateTime(new Date(last))}</td>
          <td className="eg-acts">
            <button
              type="button"
              className="btn sm"
              disabled={busy}
              aria-label={t("allowPattern", { pattern })}
              onClick={() => onPattern?.(pattern, entries[0].port, project)}
            >
              {t("allow")}
            </button>
          </td>
        </tr>
        {shown && entries.map((e) => entryRow(e, fresh, true))}
      </Fragment>
    );
  };

  // rowsOf is a group's rows in its entries' order: the members of a pattern
  // (two or more, ruleable) leave it for their pattern's row.
  const rowsOf = (g: HostGroup) => {
    const patternOf = (e: EgressLogEntry) =>
      onPattern && e.pattern && e.ruleable
        ? `${g.id}:${e.pattern}:${e.port}`
        : null;
    const members = new Map<string, EgressLogEntry[]>();
    for (const e of g.entries) {
      const k = patternOf(e);
      if (k !== null) members.set(k, [...(members.get(k) ?? []), e]);
    }
    const stood = new Set<string>();
    return g.entries.map((e) => {
      const k = patternOf(e);
      const same = k === null ? undefined : members.get(k);
      if (k === null || !same || same.length < 2) return entryRow(e, g.fresh);
      if (stood.has(k)) return null;
      stood.add(k);
      return patternRow(k, same, g.fresh);
    });
  };

  const filled = groups.filter((g) => g.entries.length > 0);
  if (!waiting && filled.length === 0) {
    return <p className="page-note">{empty}</p>;
  }
  return (
    <table className="eg-table">
      <thead>
        <tr>
          <th scope="col">{t("recentHost")}</th>
          <th scope="col">{resultHead}</th>
          <th scope="col">{t("recentFrom")}</th>
          <th scope="col" className="num">
            {t("recentCount")}
          </th>
          <th scope="col">{t("recentLast")}</th>
          <th scope="col" aria-label={t("recentActions")} />
        </tr>
      </thead>
      <tbody>
        {waiting}
        {filled.map((g) => (
          <Fragment key={g.id}>
            {g.title && <GroupRow title={g.title} count={g.count} span={6} />}
            {rowsOf(g)}
          </Fragment>
        ))}
      </tbody>
    </table>
  );
}

// Standing is where a host found by the search stands, in the results' order.
const standingOrder = [
  "decide",
  "hour",
  "allowed",
  "blocked",
  "builtin",
  "seen",
] as const;
type Standing = (typeof standingOrder)[number];

const standingPill = {
  decide: "pill-sun",
  hour: "pill-ok",
  allowed: "pill-ok",
  blocked: "pill-err",
  builtin: "pill-mute",
  seen: "pill-mute",
} as const satisfies Record<Standing, string>;

const standingText = {
  decide: "standsDecide",
  allowed: "standsAllowed",
  blocked: "standsBlocked",
  builtin: "standsBuiltin",
  seen: "standsSeen",
} as const satisfies Record<Exclude<Standing, "hour">, string>;

// Found is one row of the search: a host (or a rule's pattern) with where it
// stands, what stands for it (a rule, an allowance, else only the log) and
// what the log knows of it. texts is what the search looks at.
interface Found {
  id: string;
  host: string;
  standing: Standing;
  ports: string;
  why?: string;
  // wider: only the log names the host, a rule wider than it decides it.
  wider?: boolean;
  description?: string;
  rule?: EgressRule;
  allowance?: EgressAllowance;
  entries: EgressLogEntry[];
  texts: string[];
}

// standings is every host and port the page has loaded, once each, with its
// strongest standing: blocked, allowed for an hour, allowed, built-in, to
// decide, seen only. A row whose every port a stronger one holds is left out;
// the log's entries join the row that holds them.
function standings(
  t: T,
  data: Data,
  running: EgressAllowance[],
  nameOf: NameOf,
): Found[] {
  const rows: Found[] = [];
  const held = new Map<string, Found>();
  const add = (
    row: Omit<Found, "entries" | "texts">,
    ports: readonly (number | "every")[],
  ) => {
    const free = ports.filter((p) => !held.has(`${row.host}:${p}`));
    if (free.length === 0) return;
    const full = { ...row, entries: [], texts: [] };
    for (const p of free) held.set(`${row.host}:${p}`, full);
    rows.push(full);
  };
  const addRules = (verdict: EgressVerdict, standing: Standing) => {
    for (const r of data.rules) {
      if (r.verdict !== verdict) continue;
      const net = r.kind === "net";
      add(
        {
          id: `rule:${r.id}`,
          host: r.pattern,
          standing,
          ports: net ? t("everyPort") : portText(t, r.port),
          description: r.description,
          rule: r,
        },
        net ? ["every"] : portsOf(r.port),
      );
    }
  };
  for (const a of data.overview.own) {
    add(
      {
        id: `own:${a.name}:${a.address}`,
        host: a.address,
        standing: "blocked",
        ports: t("everyPort"),
        why: t("ownFrom", { name: a.name }),
      },
      ["every"],
    );
  }
  addRules("deny", "blocked");
  for (const a of running) {
    add(
      {
        id: `hour:${a.id}`,
        host: a.host,
        standing: "hour",
        ports: portText(t, a.port),
        description: a.description,
        allowance: a,
      },
      portsOf(a.port),
    );
  }
  addRules("allow", "allowed");
  for (const b of data.overview.builtin) {
    add(
      {
        id: `builtin:${b.pattern}`,
        host: b.pattern,
        standing: "builtin",
        ports: portText(t),
        why: b.why,
        description: b.description,
      },
      portsOf(),
    );
  }

  const undecided = new Set(data.unapproved.entries.map(keyOf));
  const logged = new Map(
    [...data.log, ...data.unapproved.entries].map((e) => [keyOf(e), e]),
  );
  for (const [k, e] of logged) {
    const holder = held.get(k) ?? held.get(`${e.host}:every`);
    if (holder) {
      holder.entries.push(e);
      continue;
    }
    // No rule names the host itself: a wider one may decide it (the server's
    // result is by the rules now).
    const standing =
      e.result === "blocked" || e.result === "allowed" || e.result === "builtin"
        ? e.result
        : undecided.has(k)
          ? "decide"
          : "seen";
    rows.push({
      id: `log:${k}`,
      host: e.host,
      standing,
      ports: t("port", { port: e.port }),
      wider: standing !== "seen" && standing !== "decide",
      description: e.description,
      entries: [e],
      texts: [],
    });
  }

  for (const row of rows) {
    row.entries.sort(byLast);
    row.description ??= row.entries.find((e) => e.description)?.description;
    row.texts = [
      row.host,
      row.why,
      row.description,
      nameOf(row.rule?.projectId),
      ...projectNames(row.entries, nameOf),
    ].filter((s): s is string => s !== undefined);
  }
  const rank = (r: Found) => standingOrder.indexOf(r.standing);
  return rows.sort(
    (a, b) =>
      rank(a) - rank(b) ||
      (lastOf(b) ?? 0) - (lastOf(a) ?? 0) ||
      a.host.localeCompare(b.host),
  );
}

// lastOf is a found host's last connection: the log's, or its rule's last use.
function lastOf(f: Found): number | undefined {
  const times = [f.entries[0]?.lastSeen, f.rule?.lastUsed]
    .filter((s) => s !== undefined)
    .map((s) => Date.parse(s));
  return times.length > 0 ? Math.max(...times) : undefined;
}

// FoundTable is the search's one list across all the page's lists.
function FoundTable({
  found,
  fresh,
  ahead,
  nameOf,
  busy,
  onClear,
  onRule,
  onHour,
  onRemove,
  onAlways,
  onEnd,
}: {
  found: Found[];
  fresh: ReadonlySet<string>;
  ahead: number;
  nameOf: NameOf;
  busy: boolean;
  onClear: () => void;
  onRule: OnRule;
  onHour: (e: EgressLogEntry) => void;
  onRemove: (r: EgressRule) => void;
  onAlways: OnAlways;
  onEnd: OnEnd;
}) {
  const { t } = useTranslation("egress");
  const [asking, setAsking] = useState<string | null>(null);

  const actions = (f: Found) => {
    if (f.allowance)
      return (
        <HourActions
          allowance={f.allowance}
          projectId={f.entries[0]?.projectIds[0]}
          busy={busy}
          onAlways={onAlways}
          onEnd={onEnd}
        />
      );
    const { rule } = f;
    if (rule)
      return (
        asking !== rule.id && (
          <RemoveButton
            rule={rule}
            busy={busy}
            onAsk={() => setAsking(rule.id)}
          />
        )
      );
    // Only the log stands for it. A wider block wins over any Allow.
    if (!f.id.startsWith("log:") || f.standing === "blocked") return null;
    return (
      <EntryActions
        e={f.entries[0]}
        busy={busy}
        onRule={onRule}
        onHour={f.standing === "decide" ? onHour : undefined}
      />
    );
  };

  const row = (f: Found) => {
    const isNew =
      f.standing === "decide" && f.entries.some((e) => fresh.has(keyOf(e)));
    const from = projectNames(f.entries, nameOf);
    const last = lastOf(f);
    return (
      <tr key={f.id} className={isNew ? "is-new" : undefined}>
        <td>
          <code className="eg-host">{f.host}</code>
          {isNew && <NewChip />}
          {f.why && <span className="eg-sub">{f.why}</span>}
          {f.description && (
            <span className="eg-sub eg-what">{f.description}</span>
          )}
          <span className="eg-sub">{f.ports}</span>
          {f.rule && asking === f.rule.id && (
            <ConfirmRemove
              rule={f.rule}
              busy={busy}
              onRemove={onRemove}
              onClose={() => setAsking(null)}
            />
          )}
        </td>
        <td>
          <span className={`label-pill ${standingPill[f.standing]}`}>
            {f.allowance
              ? t("standsHour", {
                  time: formatTime(new Date(f.allowance.until)),
                })
              : f.standing !== "hour" && t(standingText[f.standing])}
          </span>
          {f.allowance && (
            <span className="eg-left">
              <MinutesLeft
                key={f.allowance.until}
                until={f.allowance.until}
                ahead={ahead}
              />
            </span>
          )}
          {f.wider && <span className="eg-left">{t("byWider")}</span>}
          {f.standing === "seen" && (
            <span className="eg-left">{t("seenOnly")}</span>
          )}
        </td>
        <td>
          {from.length > 0 ? (
            from.join(", ")
          ) : f.rule ? (
            <FirstAsker rule={f.rule} nameOf={nameOf} />
          ) : (
            t("none")
          )}
        </td>
        <td className="num">
          {formatNumber(f.entries.reduce((n, e) => n + e.count, 0))}
        </td>
        <td className="when">
          {last !== undefined ? formatDateTime(new Date(last)) : t("never")}
        </td>
        <td className="eg-acts">{actions(f)}</td>
      </tr>
    );
  };

  return (
    <>
      <div className="eg-found">
        <span role="status">
          {found.length > 0
            ? t("found", {
                count: found.length,
                n: formatNumber(found.length),
              })
            : t("nothing")}
        </span>
        <button type="button" className="btn sm ghost" onClick={onClear}>
          {t("clearFind")}
        </button>
      </div>
      {found.length > 0 && (
        <table className="eg-table">
          <thead>
            <tr>
              <th scope="col">{t("recentHost")}</th>
              <th scope="col">{t("colStands")}</th>
              <th scope="col">{t("recentFrom")}</th>
              <th scope="col" className="num">
                {t("recentCount")}
              </th>
              <th scope="col">{t("recentLast")}</th>
              <th scope="col" aria-label={t("recentActions")} />
            </tr>
          </thead>
          <tbody>{found.map(row)}</tbody>
        </table>
      )}
    </>
  );
}
