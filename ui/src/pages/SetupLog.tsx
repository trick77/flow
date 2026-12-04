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

// The sandbox's setup log spans every project and puts each repository's log
// after a header line, "== owner/name (project): <script or checkout error> ==",
// which the server marks (header): a script printing the same text is no header.

// SetupLogProject names the project whose parts a card shows: its name and its
// repositories' owner/name.
export interface SetupLogProject {
  name: string;
  repos: readonly string[];
}

// ofProject keeps the lines of the given project's repositories: each header
// that names one of them and the project, and the lines up to the next header.
// Another project with the same repository keeps its own parts. Lines before
// the first header shown belong to a part the page does not say: left out
// until earlier lines are read.
export function ofProject(
  lines: readonly SetupLine[],
  project: SetupLogProject,
): SetupLine[] {
  const prefixes = project.repos.map((r) => `== ${r} (${project.name}): `);
  let keep = false;
  return lines.filter((l) => {
    if (l.header) {
      keep = prefixes.some((p) => l.text.startsWith(p));
    }
    return keep;
  });
}

// SetupLog shows the sandbox's last setup run's log in a scrollable monospace
// block; with project only that project's parts (a project's card). It reads
// the end first (a failed script's error and exit status are there) and
// earlier lines a page at a time on demand; while lines before the first read
// exist, a note says the log is truncated.
export function SetupLog({ project }: { project?: SetupLogProject }) {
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
  const shown = project ? ofProject(all, project) : all;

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
