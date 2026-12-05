import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
} from "react";
import { useTranslation } from "react-i18next";

import { errorCode, getSetupLog } from "../api";
import type {
  ErrorCode,
  SetupLine,
  SetupLog as SetupLogAnswer,
} from "../api/types.gen";
import { formatNumber } from "../i18n/format";

// The API answers at most this many lines at once.
const PAGE = 1000;

// While a setup runs, newer lines are read this often (ms).
const POLL = 2000;

// A block scrolled to within this many pixels of its end follows new lines.
const STICK = 16;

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

// noRun says an answer names no run (flowd does not answer during setup): it
// carries no lines and must not pass for a new run's empty log.
function noRun(got: SetupLogAnswer): boolean {
  return got.run === "" && got.lines.length === 0;
}

// SetupLog shows the sandbox's last setup run's log in a scrollable monospace
// block; with project only that project's parts (a project's card). It reads
// the end first (a failed script's error and exit status are there) and
// earlier lines a page at a time on demand; while lines before the first read
// exist, a note says the log is truncated. With live (a setup runs) it reads
// newer lines every POLL while the page is visible, and once more when live
// ends. A log that starts over (an answer of another run, a page not following
// the last line read, a new run going live) is read from its end again.
export function SetupLog({
  project,
  live = false,
}: {
  project?: SetupLogProject;
  live?: boolean;
}) {
  const { t } = useTranslation("projects");
  const [state, setState] = useState<State>({ kind: "loading" });
  const [earlier, setEarlier] = useState<"idle" | "loading" | ErrorCode>(
    "idle",
  );
  const [newer, setNewer] = useState<ErrorCode | null>(null);

  // read: the lines read so far, null until the end was read. Reads run one
  // after another (queue) so none appends what another already has; pending
  // counts the ones queued, a poll is skipped while one waits.
  const read = useRef<SetupLine[] | null>(null);
  // logRun: the runs the lines read come from (SetupLog.run). A new run
  // numbers its lines on from the old one's: an answer of another run means
  // the lines read are no longer the log's, the end is read again.
  const logRun = useRef<string | null>(null);
  const alive = useRef(true);
  const queue = useRef<Promise<void>>(Promise.resolve());
  const pending = useRef(0);
  // height: the block's scroll height when last laid out, null to open it at
  // its end.
  const height = useRef<number | null>(null);

  const put = useCallback((lines: SetupLine[]) => {
    read.current = lines;
    setState({ kind: "ready", lines });
  }, []);

  // readTail reads the end of the log: the first read, and again when the log
  // started over. A failure keeps the lines already shown.
  const readTail = useCallback(async () => {
    try {
      const got = await getSetupLog(0, PAGE);
      if (!alive.current) return;
      // No run: flowd does not answer for now, the lines read stay.
      if (noRun(got) && read.current !== null && read.current.length > 0) {
        return;
      }
      if (read.current !== null) height.current = null;
      logRun.current = got.run;
      put(got.lines);
      setEarlier("idle");
      setNewer(null);
    } catch (err) {
      if (!alive.current) return;
      if (read.current === null) {
        setState({ kind: "error", code: errorCode(err) });
      } else {
        setNewer(errorCode(err));
      }
    }
  }, [put]);

  // readNewer appends the lines after the last one read, page after page
  // until one is not full.
  const readNewer = useCallback(async () => {
    if (read.current === null) return readTail();
    try {
      for (;;) {
        const have = read.current;
        const after = have.length > 0 ? have[have.length - 1].n : 0;
        const got = await getSetupLog(after);
        if (!alive.current) return;
        if (noRun(got) && have.length > 0) return;
        if (
          got.run !== logRun.current ||
          (got.lines.length > 0 && got.lines[0].n !== after + 1)
        ) {
          return readTail();
        }
        if (got.lines.length > 0) put([...read.current, ...got.lines]);
        setNewer(null);
        if (got.lines.length < PAGE) return;
      }
    } catch (err) {
      if (alive.current) setNewer(errorCode(err));
    }
  }, [put, readTail]);

  const run = useCallback((step: () => Promise<void>) => {
    pending.current++;
    queue.current = queue.current.then(step).finally(() => {
      pending.current--;
    });
  }, []);

  useEffect(() => {
    alive.current = true;
    run(readTail);
    return () => {
      alive.current = false;
    };
  }, [run, readTail]);

  // wasLive: live at the last effect; a change either way reads once.
  const wasLive = useRef(live);
  useEffect(() => {
    const was = wasLive.current;
    wasLive.current = live;
    if (!live) {
      if (was) run(readNewer);
      return;
    }
    // A run that goes live starts the log over.
    if (!was) run(readTail);
    const tick = () => {
      if (!document.hidden && pending.current === 0) run(readNewer);
    };
    const timer = setInterval(tick, POLL);
    const shown = () => {
      if (!document.hidden) tick();
    };
    document.addEventListener("visibilitychange", shown);
    return () => {
      clearInterval(timer);
      document.removeEventListener("visibilitychange", shown);
    };
  }, [live, run, readNewer, readTail]);

  const all = state.kind === "ready" ? state.lines : [];
  const shown = project ? ofProject(all, project) : all;

  // The block opens at its end; earlier lines put in above keep the lines in
  // view where they were; newer lines are followed while the block is
  // scrolled to its end, not while someone reads further up.
  const pre = useRef<HTMLPreElement>(null);
  const top = useRef<number | null>(null);
  const lineCount = shown.length;
  const firstN = shown.length > 0 ? shown[0].n : null;
  useLayoutEffect(() => {
    const el = pre.current;
    if (!el) {
      height.current = null;
      return;
    }
    const was = height.current;
    if (was === null) {
      el.scrollTop = el.scrollHeight;
    } else if (firstN !== top.current) {
      el.scrollTop = el.scrollTop + el.scrollHeight - was;
    } else if (was - el.scrollTop - el.clientHeight <= STICK) {
      el.scrollTop = el.scrollHeight;
    }
    height.current = el.scrollHeight;
    top.current = firstN;
  }, [lineCount, firstN]);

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
  const newerNote = newer !== null && (
    <p className="setup-log-note" role="status">
      {t("setupLogNewerFailed")} {t(newer, { ns: "errors" })}
    </p>
  );
  if (all.length === 0) {
    return (
      <>
        <p className="setup-log-note">{t("setupLogEmpty")}</p>
        {newerNote}
      </>
    );
  }
  const first = all[0].n;

  // loadEarlier reads the page that ends right before the first line read.
  const loadEarlier = () => {
    setEarlier("loading");
    getSetupLog(Math.max(first - 1 - PAGE, 0)).then(
      (got) => {
        if (!alive.current) return;
        const have = read.current ?? [];
        if (have.length === 0 || have[0].n !== first) {
          // The log was read again meanwhile: this page is no longer its.
          setEarlier("idle");
          return;
        }
        if (got.run !== logRun.current) {
          // Another run: the lines read are no longer the log's.
          setEarlier("idle");
          run(readTail);
          return;
        }
        put([...got.lines.filter((l) => l.n < first), ...have]);
        setEarlier("idle");
      },
      (err: unknown) => {
        if (alive.current) setEarlier(errorCode(err));
      },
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
      {newerNote}
    </>
  );
}
