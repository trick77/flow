import { useEffect, useState, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { acknowledgeSignal, errorCode, getSignal } from "../api";
import type {
  ErrorCode,
  Project,
  Signal,
  SignalDetail,
} from "../api/types.gen";
import {
  formatDateTime,
  formatDuration,
  formatNumber,
  formatTime,
  formatUsd,
} from "../i18n/format";
import { Page } from "../pages/Page";
import { Icon } from "../shell/Icon";
import { ProjectBadge } from "../shell/ProjectBadge";
import {
  type FoldedFinding,
  foldFindings,
  leadFinding,
  LevelChip,
  LoadFailed,
  SignalPill,
  stepKeys,
  stepStates,
  useSeparator,
} from "./parts";
import "./signals.css";

// The five steps' times: the four the run moved at, then its end.
const stepTimes = (s: Signal): (string | undefined)[] => [
  s.progress.planCheckAt,
  s.progress.buildingAt,
  s.progress.gateAt,
  s.progress.deployedAt,
  s.finishedAt,
];

// prettyJson shows a payload as it was sent, formatted when it is JSON.
function prettyJson(payload: string): string {
  try {
    return JSON.stringify(JSON.parse(payload), null, 2);
  } catch {
    return payload;
  }
}

// hotTriggers are the ones that say the fix is due at once.
const hot = (trigger: string) => trigger === "kev" || trigger === "exploit";

// byVulnerability groups the rows by their vulnerability, in the order it
// first comes up: one that sits in several packages is explained once.
function byVulnerability(
  rows: readonly FoldedFinding[],
): [string, FoldedFinding[]][] {
  const groups = new Map<string, FoldedFinding[]>();
  for (const f of rows) {
    const g = groups.get(f.vulnId);
    if (g) g.push(f);
    else groups.set(f.vulnId, [f]);
  }
  return [...groups];
}

// SignalDetailPage is one signal's own page: what Radar found in the
// repository and how it explains each vulnerability, the run Flow started for
// it with its five steps, what it ended as, and the payloads the push came
// with. The state follows the app's list (the stream's signal.updated
// frames); the explanations and payloads are read when the page opens and
// again with every such change, since Radar's explanations arrive late.
export function SignalDetailPage({
  signalId,
  signals,
  loaded,
  error,
  projects,
  onReload,
  onList,
  onOpenSession,
  onBack,
}: {
  signalId: string;
  signals: Signal[];
  loaded: boolean;
  error: ErrorCode | null;
  projects: Project[];
  // Loads the list again: after a load that failed and after an acknowledge.
  onReload: () => void;
  // Back to the list of signals.
  onList: () => void;
  onOpenSession: (sessionId: string) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("signals");
  const [detail, setDetail] = useState<SignalDetail | null>(null);
  const [loadError, setLoadError] = useState<ErrorCode | null>(null);
  const [rev, setRev] = useState(0);
  const [busy, setBusy] = useState(false);
  const [ackError, setAckError] = useState<ErrorCode | null>(null);

  // The list's entry is the stream's: what it holds is the newest state. A
  // change replaces the entry, which reads the detail again.
  const listed = signals.find((x) => x.id === signalId);

  useEffect(() => {
    // A reload keeps what shows until its answer; only the newest answer
    // counts.
    let current = true;
    getSignal(signalId).then(
      (d) => {
        if (current) {
          setLoadError(null);
          setDetail(d);
        }
      },
      (err: unknown) => {
        if (current) setLoadError(errorCode(err));
      },
    );
    return () => {
      current = false;
    };
  }, [signalId, rev, listed]);

  const s = listed ?? detail?.signal;
  const up = (
    <button type="button" className="sig-back" onClick={onList}>
      <Icon name="back" />
      {t("back")}
    </button>
  );
  if (!s) {
    return (
      <Page title={t("title")} lead={t("lead")} above={up} onBack={onBack}>
        {loadError === "not_found" ? (
          <p className="page-note">{t("notFound")}</p>
        ) : loadError ? (
          <LoadFailed error={loadError} onRetry={() => setRev((n) => n + 1)} />
        ) : error ? (
          <LoadFailed error={error} onRetry={onReload} />
        ) : (
          <p className="page-note">
            {t(loaded && !error ? "notFound" : "loading")}
          </p>
        )}
      </Page>
    );
  }
  const ack = () => {
    setBusy(true);
    setAckError(null);
    acknowledgeSignal(s.id).then(
      () => {
        setBusy(false);
        setRev((n) => n + 1);
        onReload();
      },
      (err: unknown) => {
        setBusy(false);
        setAckError(errorCode(err));
      },
    );
  };
  return (
    <Detail
      signal={s}
      projects={projects}
      detail={detail}
      busy={busy}
      ackError={ackError}
      above={up}
      onAck={ack}
      onOpenSession={onOpenSession}
      onBack={onBack}
    />
  );
}

function Detail({
  signal: s,
  projects,
  detail,
  busy,
  ackError,
  above,
  onAck,
  onOpenSession,
  onBack,
}: {
  signal: Signal;
  projects: readonly Project[];
  detail: SignalDetail | null;
  busy: boolean;
  ackError: ErrorCode | null;
  above: ReactNode;
  onAck: () => void;
  onOpenSession: (sessionId: string) => void;
  onBack?: () => void;
}) {
  const { t } = useTranslation("signals");
  const sep = useSeparator();
  const project = projects.find((p) => p.id === s.projectId);
  const session =
    s.sessionId !== undefined && !s.sessionArchived ? s.sessionId : undefined;
  const folded = foldFindings(s.findings);
  const top = leadFinding(folded);
  const count = folded.length;
  const states = stepStates(s);
  const times = stepTimes(s);
  return (
    <Page
      above={above}
      kicker={
        <span className="sig-head">
          <span className="src">
            <Icon name="shield" />
            {t("source")}
          </span>
          {s.projectId !== undefined && (
            <span className="p">
              <ProjectBadge project={project} name={s.projectName} />
              <span>{s.projectName}</span>
            </span>
          )}
        </span>
      }
      title={`${s.repo}${sep}${t("findingsCount", {
        count,
        n: formatNumber(count),
      })}`}
      lead={t("received", { at: formatDateTime(new Date(s.createdAt)) })}
      action={<SignalPill signal={s} />}
      onBack={onBack}
    >
      {ackError && (
        <p className="page-error" role="alert">
          {t("ackFailed")} {t(ackError, { ns: "errors" })}
        </p>
      )}
      <div className="box-card">
        <div className="box-h">
          <span>{t("findings")}</span>
          <span>
            {t("highestLevel")} {top && <LevelChip level={top.level} />}
          </span>
        </div>
        <div className="tbl sig-findings">
          <table>
            <thead>
              <tr>
                <th>{t("colVulnerability")}</th>
                <th>{t("colLevel")}</th>
                <th>{t("colTriggers")}</th>
                <th>{t("colEcosystem")}</th>
                <th>{t("colPackage")}</th>
                <th>{t("colVersion")}</th>
                <th>{t("colAffected")}</th>
              </tr>
            </thead>
            {byVulnerability(folded).map(([vulnId, rows]) => {
              const plain = detail?.texts.find(
                (x) => x.vulnId === vulnId,
              )?.plain;
              return (
                <tbody key={vulnId}>
                  {rows.map((f) => (
                    <FindingRow key={f.key} finding={f} />
                  ))}
                  {plain && (
                    <tr className="why">
                      <td colSpan={7}>
                        <p title={t("plainSource")}>{plain}</p>
                      </td>
                    </tr>
                  )}
                </tbody>
              );
            })}
          </table>
        </div>
      </div>
      <div className="d-grid sec">
        <div className="box-card">
          <div className="box-h">
            <span>{t("run")}</span>
            <span>{t("runNote")}</span>
          </div>
          <ol className="tline">
            {stepKeys.map((key, i) => {
              const at = times[i];
              return (
                <li
                  key={key}
                  className={`tl-row ${
                    states[i] === "done"
                      ? "ok"
                      : states[i] === "skip"
                        ? "skip"
                        : ""
                  }`}
                >
                  <span className="tl-dot" />
                  <span className="tl-time">
                    {at === undefined ? "–" : formatTime(new Date(at))}
                  </span>
                  <span className="tl-step">
                    {t(key)}
                    {i === 4 && s.summary && (
                      <div className="s">{s.summary}</div>
                    )}
                  </span>
                </li>
              );
            })}
          </ol>
        </div>
        <div className="box-card">
          <div className="box-h">
            <span>{t("summary")}</span>
          </div>
          <dl className="facts">
            <dt>{t("outcome")}</dt>
            <dd>
              <SignalPill signal={s} />
            </dd>
            <dt>{t("duration")}</dt>
            <dd>
              {s.durationMs === undefined ? "–" : formatDuration(s.durationMs)}
            </dd>
            <dt>{t("cost")}</dt>
            <dd>{s.costUsd === undefined ? "–" : formatUsd(s.costUsd)}</dd>
          </dl>
          {s.summary && <p className="sig-sum">{s.summary}</p>}
          {s.error && <p className="sig-note bad">{s.error}</p>}
          <div className="side-acts">
            {session && (
              <button
                type="button"
                className="btn primary"
                onClick={() => onOpenSession(session)}
              >
                {t("openSession")}
              </button>
            )}
            {s.attention && (
              <button
                type="button"
                className="btn"
                disabled={busy}
                onClick={onAck}
              >
                {t("acknowledge")}
              </button>
            )}
          </div>
        </div>
      </div>
      <details className="raw">
        <summary>
          <Icon name="chevRight" />
          {t("raw")}
          <span className="hint">
            {t("deliveries", {
              count: detail?.deliveries.length ?? 0,
              n: formatNumber(detail?.deliveries.length ?? 0),
            })}
          </span>
        </summary>
        {(detail?.deliveries ?? []).map((d) => (
          <div className="sig-raw" key={d.id}>
            <div className="sig-raw-h">
              {t("received", { at: formatDateTime(new Date(d.receivedAt)) })}
              <span className="mono">{d.id}</span>
            </div>
            <pre className="cmd">{prettyJson(d.payload)}</pre>
          </div>
        ))}
      </details>
    </Page>
  );
}

// FindingRow is one folded finding of the push: its id as a link into Radar,
// how soon the fix is due, why, what moves, and the images it affects.
function FindingRow({ finding: f }: { finding: FoldedFinding }) {
  const { t } = useTranslation("signals");
  return (
    <tr>
      <td>
        <a
          className="vuln"
          href={f.url}
          title={t("openInRadar")}
          target="_blank"
          rel="noreferrer"
        >
          {f.vulnId}
          <Icon name="external" />
        </a>
      </td>
      <td>
        <LevelChip level={f.level} />
      </td>
      <td>
        <span className="tg">
          {f.triggers.map((g) => (
            <span key={g} className={hot(g) ? "trig hot" : "trig"}>
              {g}
            </span>
          ))}
        </span>
      </td>
      <td>{f.ecosystem}</td>
      <td className="mono">{f.package}</td>
      <td className="ver">
        {f.version}
        <span className="ar">→</span>
        <span className="to">{f.fixedIn}</span>
      </td>
      <td className="aff">
        <ul>
          {f.affected.map((a) => (
            <li key={JSON.stringify([a.image, a.productId, a.running])}>
              <span className="img">{a.image || "–"}</span>
              {a.running && <span className="run">{a.running}</span>}
            </li>
          ))}
        </ul>
      </td>
    </tr>
  );
}
