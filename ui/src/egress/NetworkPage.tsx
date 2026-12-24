import {
  Fragment,
  useCallback,
  useEffect,
  useRef,
  useState,
  type FormEvent,
} from "react";
import { useTranslation } from "react-i18next";

import {
  createEgressRule,
  deleteEgressRule,
  errorCode,
  getEgress,
  getEgressUnapproved,
  listEgressLog,
  listEgressRules,
  markEgressSeen,
} from "../api";
import type {
  EgressLogEntry,
  EgressOverview,
  EgressUnapproved,
  EgressResult,
  EgressRule,
  EgressVerdict,
  ErrorCode,
  Project,
} from "../api/types.gen";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Page } from "../pages/Page";
import { Icon } from "../shell";
import { panelId, tabId, Tabs } from "../usage/Tabs";
import "../usage/usage.css";
import { EgressStatus } from "./NetworkSection";
import "./egress.css";

type Tab = "allowed" | "blocked" | "unapproved" | "recent" | "builtin";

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
  log: EgressLogEntry[];
  unapproved: EgressUnapproved;
}

const matches = (q: string, ...texts: (string | undefined)[]) =>
  q === "" || texts.some((s) => s?.toLowerCase().includes(q));

// NetworkPage is the sandbox's host lists: what it may reach (Allowed), what
// it may not (Blocked, hosts and IPv4 networks, with Flow's own address),
// what no rule decided in the last 7 days (Unapproved), what it reached or
// tried (Recent, with Allow and Block) and what Flow allows without a rule
// (Built-in). One list for the whole sandbox: a project is only the one that
// asked first. rev changes with the app stream's network questions,
// descriptions and unseen hosts: each change reads the lists again. The page
// opens on Unapproved, its first tab; that tab shown in a visible window
// marks its hosts seen.
export function NetworkPage({
  projects,
  rev = 0,
  onSettings,
  onBack,
}: {
  projects: Project[];
  rev?: string | number;
  onSettings: () => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("egress");
  const [data, setData] = useState<Data | null>(null);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [tab, setTab] = useState<Tab>("unapproved");
  const [filter, setFilter] = useState("");
  const [actionError, setActionError] = useState<string | null>(null);
  const [busy, setBusy] = useState(false);

  // Reads come in quick succession (egress.described, own changes): only
  // the newest one's answer counts, an older one never overwrites it.
  const generation = useRef(0);
  const load = useCallback(() => {
    const gen = ++generation.current;
    Promise.all([
      getEgress(),
      listEgressRules(),
      listEgressLog(),
      getEgressUnapproved(),
    ]).then(
      ([overview, rules, log, unapproved]) => {
        if (gen !== generation.current) return;
        setData({ overview, rules, log, unapproved });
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

  // Unapproved shown in a visible window marks what it shows seen: on
  // opening the tab, on a read that brought a newer mark, on the window
  // turning visible. Each mark is posted once; a failed post is tried again
  // next time.
  const through = data?.unapproved.through;
  const posted = useRef<string | null>(null);
  useEffect(() => {
    if (tab !== "unapproved" || through === undefined) return;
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
  }, [tab, through]);

  const nameOf = (id?: string) =>
    id === undefined
      ? undefined
      : (projects.find((p) => p.id === id)?.name ?? id);

  // act runs one change and reads the lists again; a refusal says why.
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
      },
    );
  };

  const up = (
    <button type="button" className="eg-up" onClick={onSettings}>
      <Icon name="back" />
      {t("backToSettings")}
    </button>
  );
  if (!data) {
    return (
      <Page title={t("title")} lead={t("lead")} above={up} onBack={onBack}>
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

  const q = filter.trim().toLowerCase();
  const allowed = data.rules.filter((r) => r.verdict === "allow");
  const blocked = data.rules.filter((r) => r.verdict === "deny");
  const own = data.overview.own;
  const tabs = [
    ["unapproved", t("tabUnapproved"), undefined, data.unapproved.total],
    ["allowed", t("tabAllowed"), undefined, allowed.length],
    ["blocked", t("tabBlocked"), undefined, blocked.length + own.length],
    ["recent", t("tabRecent"), undefined, data.log.length],
    ["builtin", t("tabBuiltin"), undefined, data.overview.builtin.length],
  ] as const;

  const logMatches = (e: EgressLogEntry) =>
    matches(q, e.host, ...e.projectIds.map((id) => nameOf(id)));
  const onRule = (e: EgressLogEntry, verdict: EgressVerdict) =>
    act(() =>
      createEgressRule({
        pattern: e.host,
        port: e.port,
        verdict,
        ...(e.projectIds[0] ? { projectId: e.projectIds[0] } : {}),
      }),
    );

  const ruleList = (rules: EgressRule[]) => {
    const shown = rules.filter((r) =>
      matches(q, r.pattern, nameOf(r.projectId)),
    );
    return (
      <RuleTable
        rules={shown}
        own={
          tab === "blocked"
            ? own.filter((a) => matches(q, a.address, a.name))
            : []
        }
        empty={
          rules.length > 0 || (tab === "blocked" && own.length > 0)
            ? t("nothing")
            : t(tab === "allowed" ? "emptyAllowed" : "emptyBlocked")
        }
        nameOf={nameOf}
        busy={busy}
        onRemove={(r) => act(() => deleteEgressRule(r.id))}
      />
    );
  };

  return (
    <Page title={t("title")} lead={t("lead")} above={up} onBack={onBack}>
      <EgressStatus
        o={data.overview}
        onChecked={(overview) => setData((d) => (d ? { ...d, overview } : d))}
      />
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
      <div
        id={panelId("eg")}
        role="tabpanel"
        aria-labelledby={tabId("eg", tab)}
        className="eg-panel"
      >
        {tab !== "builtin" && (
          <input
            className="input eg-filter"
            type="search"
            placeholder={t("filter")}
            aria-label={t("filter")}
            value={filter}
            onChange={(e) => setFilter(e.target.value)}
          />
        )}
        {actionError && <p className="page-error">{actionError}</p>}
        {(tab === "allowed" || tab === "blocked") &&
          data.overview.merge
            .filter((m) => m.verdict === (tab === "allowed" ? "allow" : "deny"))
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
        {tab === "allowed" && ruleList(allowed)}
        {tab === "blocked" && ruleList(blocked)}
        {(tab === "allowed" || tab === "blocked") && (
          <AddRule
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
        )}
        {tab === "unapproved" && (
          <Recent
            log={data.unapproved.entries.filter(logMatches)}
            empty={
              data.unapproved.entries.length > 0
                ? t("nothing")
                : t("emptyUnapproved")
            }
            note={t("unapprovedNote")}
            capped={
              data.unapproved.total > data.unapproved.entries.length
                ? t("unapprovedCapped", {
                    shown: formatNumber(data.unapproved.entries.length),
                    total: formatNumber(data.unapproved.total),
                  })
                : undefined
            }
            nameOf={nameOf}
            busy={busy}
            onRule={onRule}
            grouped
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
        )}
        {tab === "recent" && (
          <Recent
            log={data.log.filter(logMatches)}
            empty={data.log.length > 0 ? t("nothing") : t("emptyRecent")}
            note={t("recentNote")}
            nameOf={nameOf}
            busy={busy}
            onRule={onRule}
          />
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
    </Page>
  );
}

function portText(
  t: ReturnType<typeof useTranslation<"egress">>["t"],
  r: EgressRule,
) {
  if (r.kind === "net") return t("everyPort");
  return r.port ? t("port", { port: r.port }) : t("anyPort");
}

// RuleTable is one verdict's rules: host (or address) with its port, the
// project that asked first, the last use, and Remove (Unblock) behind a
// confirm. Flow's own addresses head the blocked list, read-only.
function RuleTable({
  rules,
  own,
  empty,
  nameOf,
  busy,
  onRemove,
}: {
  rules: EgressRule[];
  own: EgressOverview["own"];
  empty: string;
  nameOf: (id?: string) => string | undefined;
  busy: boolean;
  onRemove: (r: EgressRule) => void;
}) {
  const { t } = useTranslation("egress");
  const [asking, setAsking] = useState<string | null>(null);
  if (rules.length === 0 && own.length === 0) {
    return <p className="page-note">{empty}</p>;
  }
  return (
    <table className="eg-table">
      <thead>
        <tr>
          <th scope="col">{t("colHost")}</th>
          <th scope="col">{t("colFirst")}</th>
          <th scope="col">{t("colUsed")}</th>
          <th scope="col" aria-label={t("recentActions")} />
        </tr>
      </thead>
      <tbody>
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
          const deny = r.verdict === "deny";
          const confirming = asking === r.id;
          return (
            <tr key={r.id}>
              <td>
                <code className="eg-host">{r.pattern}</code>
                {r.kind === "net" && (
                  <span className="label-pill pill-mute eg-kind">
                    {t("address")}
                  </span>
                )}
                {r.description && (
                  <span className="eg-sub eg-what">{r.description}</span>
                )}
                <span className="eg-sub">{portText(t, r)}</span>
                {confirming && (
                  <div
                    className="confirm"
                    role="alertdialog"
                    aria-label={r.pattern}
                  >
                    {t(deny ? "confirmUnblock" : "confirmRemove", {
                      host: r.pattern,
                    })}
                    <div className="row-inline">
                      <button
                        type="button"
                        className="btn sm danger"
                        disabled={busy}
                        onClick={() => {
                          setAsking(null);
                          onRemove(r);
                        }}
                      >
                        {t(deny ? "unblock" : "remove")}
                      </button>
                      <button
                        type="button"
                        className="btn sm ghost"
                        onClick={() => setAsking(null)}
                      >
                        {t("cancel")}
                      </button>
                    </div>
                  </div>
                )}
              </td>
              <td>
                {nameOf(r.projectId) ?? (
                  <span className="eg-sub">
                    {t(r.asked ? "howAskedSandbox" : "howByHand")}
                  </span>
                )}
              </td>
              <td>
                {r.lastUsed ? formatDateTime(new Date(r.lastUsed)) : t("never")}
              </td>
              <td className="eg-acts">
                {!confirming && (
                  <button
                    type="button"
                    className="btn sm ghost"
                    disabled={busy}
                    aria-label={t(deny ? "unblockLabel" : "removeLabel", {
                      host: r.pattern,
                    })}
                    onClick={() => setAsking(r.id)}
                  >
                    {t(deny ? "unblock" : "remove")}
                  </button>
                )}
              </td>
            </tr>
          );
        })}
      </tbody>
    </table>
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

// Recent is hosts of the last 7 days with their result (every one, or the
// unapproved ones); a host not allowed by a rule gets Allow, one not blocked
// by a rule Block. capped says the list is cut short. grouped: the generated
// names sharing a pattern and port stand as one row where their first entry
// stood — its Allow stores the pattern (onPattern) — opened to their host rows
// below it; a lone name stays a host row.
function Recent({
  log,
  empty,
  note,
  capped,
  nameOf,
  busy,
  onRule,
  grouped = false,
  onPattern,
}: {
  log: EgressLogEntry[];
  empty: string;
  note: string;
  capped?: string;
  nameOf: (id?: string) => string | undefined;
  busy: boolean;
  onRule: (e: EgressLogEntry, verdict: EgressVerdict) => void;
  grouped?: boolean;
  onPattern?: (pattern: string, port: number, projectId?: string) => void;
}) {
  const { t } = useTranslation("egress");
  const [open, setOpen] = useState<Record<string, boolean>>({});

  // rows is what stands in the list, in the entries' order: the members of a
  // group (pattern set, ruleable, two or more) leave it for their group's row.
  const keyOf = (e: EgressLogEntry) => `${e.pattern}:${e.port}`;
  const members = new Map<string, EgressLogEntry[]>();
  if (grouped) {
    for (const e of log) {
      if (!e.pattern || !e.ruleable) continue;
      const k = keyOf(e);
      const list = members.get(k);
      if (list) list.push(e);
      else members.set(k, [e]);
    }
  }
  type Row =
    { entry: EgressLogEntry } | { group: string; entries: EgressLogEntry[] };
  const rows: Row[] = [];
  const stood = new Set<string>();
  for (const e of log) {
    const k = e.pattern && e.ruleable ? keyOf(e) : "";
    const entries = k === "" ? undefined : members.get(k);
    if (entries && entries.length > 1) {
      if (!stood.has(k)) {
        stood.add(k);
        rows.push({ group: k, entries });
      }
      continue;
    }
    rows.push({ entry: e });
  }

  const entryRow = (e: EgressLogEntry, indented?: boolean) => {
    // An address or a single-label name: no rule can name it.
    const canAllow =
      e.ruleable && e.result !== "allowed" && e.result !== "builtin";
    const canBlock =
      e.ruleable && e.result !== "blocked" && e.result !== "builtin";
    return (
      <tr
        key={`${e.host}:${e.port}`}
        className={indented ? "eg-grouped" : undefined}
      >
        <td>
          <code className="eg-host">{e.host}</code>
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
        <td>{formatDateTime(new Date(e.lastSeen))}</td>
        <td className="eg-acts">
          {canAllow && (
            <button
              type="button"
              className="btn sm"
              disabled={busy}
              onClick={() => onRule(e, "allow")}
            >
              {t("allow")}
            </button>
          )}
          {canBlock && (
            <button
              type="button"
              className="btn sm ghost"
              disabled={busy}
              onClick={() => onRule(e, "deny")}
            >
              {t("block")}
            </button>
          )}
        </td>
      </tr>
    );
  };

  // groupRow is one pattern's hosts: the pattern's row (its toggle, the count,
  // the union of their projects, the sum and the newest) and, once opened, the
  // host rows. The result pill shows when they all share one result. Allow
  // takes the pattern, the one project every host names included.
  const groupRow = (g: string, entries: EgressLogEntry[]) => {
    const pattern = entries[0].pattern ?? "";
    const shown = open[g] === true;
    const results = new Set(entries.map((e) => e.result));
    const one = results.size === 1 ? entries[0].result : undefined;
    const from = [
      ...new Set(entries.flatMap((e) => e.projectIds.map((id) => nameOf(id)))),
    ].filter((n): n is string => n !== undefined);
    const count = entries.reduce((n, e) => n + e.count, 0);
    const newest = entries.reduce((a, b) =>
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
      <Fragment key={g}>
        <tr>
          <td>
            <button
              type="button"
              className="eg-fold"
              aria-expanded={shown}
              aria-label={t(shown ? "groupHide" : "groupShow", { pattern })}
              onClick={() => setOpen((o) => ({ ...o, [g]: !o[g] }))}
            >
              <span className="chev" />
            </button>
            <code className="eg-host">{pattern}</code>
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
          <td>{formatDateTime(new Date(newest))}</td>
          <td className="eg-acts">
            {onPattern && (
              <button
                type="button"
                className="btn sm"
                disabled={busy}
                aria-label={t("allowPattern", { pattern })}
                onClick={() => onPattern(pattern, entries[0].port, project)}
              >
                {t("allow")}
              </button>
            )}
          </td>
        </tr>
        {shown && entries.map((e) => entryRow(e, true))}
      </Fragment>
    );
  };

  return (
    <>
      {log.length === 0 ? (
        <p className="page-note">{empty}</p>
      ) : (
        <table className="eg-table">
          <thead>
            <tr>
              <th scope="col">{t("recentHost")}</th>
              <th scope="col">{t("recentResult")}</th>
              <th scope="col">{t("recentFrom")}</th>
              <th scope="col" className="num">
                {t("recentCount")}
              </th>
              <th scope="col">{t("recentLast")}</th>
              <th scope="col" aria-label={t("recentActions")} />
            </tr>
          </thead>
          <tbody>
            {rows.map((r) =>
              "entry" in r ? entryRow(r.entry) : groupRow(r.group, r.entries),
            )}
          </tbody>
        </table>
      )}
      <p className="eg-note">
        {capped && `${capped} `}
        {note}
      </p>
    </>
  );
}
