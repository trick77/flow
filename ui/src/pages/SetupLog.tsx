import { useEffect, useLayoutEffect, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getSetupLog } from "../api";
import type { ErrorCode, SetupLine } from "../api/types.gen";
import { formatNumber } from "../i18n/format";

// The API answers at most this many lines at once.
const PAGE = 1000;

type State =
  | { kind: "loading" }
  | { kind: "error"; code: ErrorCode }
  | { kind: "ready"; lines: SetupLine[] };

// The sandbox's setup log puts each repository's log after a header line,
// "== owner/name: <script or checkout error> ==".
const HEADER = /^== ([^\s:]+): .* ==$/;

// ofRepos keeps the lines of the given repositories: each header of one and
// the lines up to the next header. Lines before the first header shown belong
// to a repository the page does not say: left out until earlier lines are
// read.
export function ofRepos(
  lines: readonly SetupLine[],
  repos: readonly string[],
): SetupLine[] {
  const want = new Set(repos);
  let keep = false;
  return lines.filter((l) => {
    const m = HEADER.exec(l.text);
    if (m) keep = want.has(m[1]);
    return keep;
  });
}

// SetupLog shows the sandbox's last setup run's log in a scrollable monospace
// block; with repos only those repositories' parts (a project's card). It
// reads the end first (a failed script's error and exit status are there) and
// earlier lines a page at a time on demand; while lines before the first read
// exist, a note says the log is truncated.
export function SetupLog({ repos }: { repos?: readonly string[] }) {
  const { t } = useTranslation("projects");
  const [state, setState] = useState<State>({ kind: "loading" });
  const [earlier, setEarlier] = useState<"idle" | "loading" | ErrorCode>(
    "idle",
  );

  useEffect(() => {
    let live = true;
    getSetupLog(0, PAGE).then(
      (got) => {
        if (live) setState({ kind: "ready", lines: got.lines });
      },
      (err: unknown) => {
        if (live) setState({ kind: "error", code: errorCode(err) });
      },
    );
    return () => {
      live = false;
    };
  }, []);

  const all = state.kind === "ready" ? state.lines : [];
  const shown = repos ? ofRepos(all, repos) : all;

  // The block opens at its end; earlier lines put in above keep the lines in
  // view where they were.
  const pre = useRef<HTMLPreElement>(null);
  const height = useRef<number | null>(null);
  const lineCount = shown.length;
  useLayoutEffect(() => {
    const el = pre.current;
    if (!el) return;
    el.scrollTop =
      height.current === null
        ? el.scrollHeight
        : el.scrollTop + el.scrollHeight - height.current;
    height.current = el.scrollHeight;
  }, [lineCount]);

  if (state.kind === "loading") {
    return (
      <p className="setup-log-note" role="status">
        {t("setupLogLoading")}
      </p>
    );
  }
  if (state.kind === "error") {
    return (
      <p className="pcard-err" role="alert">
        {t("setupLogFailed")} {t(state.code, { ns: "errors" })}
      </p>
    );
  }
  if (all.length === 0) {
    return <p className="setup-log-note">{t("setupLogEmpty")}</p>;
  }
  const first = all[0].n;

  // loadEarlier reads the page that ends right before the first line read.
  const loadEarlier = () => {
    setEarlier("loading");
    getSetupLog(Math.max(first - 1 - PAGE, 0)).then(
      (got) => {
        const before = got.lines.filter((l) => l.n < first);
        setState({ kind: "ready", lines: [...before, ...all] });
        setEarlier("idle");
      },
      (err: unknown) => setEarlier(errorCode(err)),
    );
  };

  return (
    <>
      {first > 1 && (
        <div className="setup-log-note row-inline">
          <span>
            {t("setupLogTruncated", {
              count: shown.length,
              n: formatNumber(shown.length),
            })}
          </span>
          <button
            type="button"
            className="btn sm"
            onClick={loadEarlier}
            disabled={earlier === "loading"}
          >
            {earlier === "loading"
              ? t("setupLogEarlierLoading")
              : t("setupLogEarlier")}
          </button>
        </div>
      )}
      {earlier !== "idle" && earlier !== "loading" && (
        <p className="pcard-err" role="alert">
          {t("setupLogFailed")} {t(earlier, { ns: "errors" })}
        </p>
      )}
      {shown.length === 0 ? (
        <p className="setup-log-note">{t("setupLogEmpty")}</p>
      ) : (
        <pre
          ref={pre}
          className="setup-log"
          tabIndex={0}
          aria-label={t("setupLog")}
        >
          {shown.map((l) => l.text).join("\n")}
        </pre>
      )}
    </>
  );
}
