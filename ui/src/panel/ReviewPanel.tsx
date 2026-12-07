import { useEffect, useState, type CSSProperties } from "react";
import { Trans, useTranslation } from "react-i18next";

import { listSessions, sandboxStartable } from "../api";
import type {
  Diff,
  DiffFile,
  ErrorCode,
  SandboxState,
  SessionSummary,
  Worktree,
} from "../api/types.gen";
import { formatNumber } from "../i18n/format";
import { clear, show } from "../notify";
import { openPreview, previewsOn, usePreviewSession } from "../preview";
import { shortBranch } from "../shell/branch";
import { ErrorBoundary } from "../shell/ErrorBoundary";
import { Icon } from "../shell/Icon";
import { useSessionTitle } from "../shell/sessionTitle";
import { useSandboxStart } from "../shell/useSandboxStart";
import { SessionLink } from "../timeline/SessionLink";
import { diffTotals, numberHunk } from "./diff";
import { PANEL_ID, PanelFrame } from "./PanelFrame";
import { useDiff } from "./useDiff";

// Counts is "+12 −3", read out as a sentence; nothing when both are zero.
function Counts({ added, removed }: { added: number; removed: number }) {
  const { t } = useTranslation("panel");
  if (added === 0 && removed === 0) return null;
  const a = formatNumber(added);
  const r = formatNumber(removed);
  return (
    <span
      className="counts"
      aria-label={t("countsLabel", { added: a, removed: r })}
    >
      <span className="add" aria-hidden="true">
        {t("added", { n: a })}
      </span>{" "}
      <span className="del" aria-hidden="true">
        {t("removed", { n: r })}
      </span>
    </span>
  );
}

const changeKeys = {
  added: "changeAdded",
  deleted: "changeDeleted",
  renamed: "changeRenamed",
} as const;

// worktreeDir is the directory a repository's worktree has in the session
// (layout.Worktree: the base name of its path), the first segment of a files
// preview's path; without the path, the repository's name after the slash.
export function worktreeDir(w: Pick<Worktree, "path" | "repo">): string {
  const base = w.path.split("/").filter((p) => p !== "");
  if (base.length > 0) return base[base.length - 1];
  const name = w.repo.split("/");
  return name[name.length - 1];
}

// pagePath is a worktree file's path in the session's files preview.
export function pagePath(dir: string, path: string): string {
  return "/" + [dir, ...path.split("/")].map(encodeURIComponent).join("/");
}

// htmlPage: a changed file a browser shows as a page, still there.
function htmlPage(file: DiffFile): boolean {
  return file.change !== "deleted" && /\.html?$/i.test(file.path);
}

// OpenPage opens a changed HTML file in a new tab through the session's
// files preview (port 0), signed in.
function OpenPage({ sessionId, to }: { sessionId: string; to: string }) {
  const { t } = useTranslation("panel");
  // The session's opens share one notice slot: another open takes the old
  // failure down.
  const open = () => {
    const slot = `preview-open-${sessionId}`;
    clear(slot);
    void openPreview(sessionId, 0, to).then((r) => {
      if (r === "opened") return;
      show(slot, {
        title: t("actionFailed", { ns: "notify" }),
        body:
          r === "blocked"
            ? t("popupBlocked", { ns: "preview" })
            : `${t("openFailed", { ns: "preview" })} ${t(r, { ns: "errors" })}`,
        icon: "alert",
        error: true,
      });
    });
  };
  return (
    <button type="button" className="btn sm dfile-open" onClick={open}>
      {t("openPage")}
    </button>
  );
}

function FileDiff({
  file,
  id,
  sessionId,
  dir,
}: {
  file: DiffFile;
  id: string;
  sessionId: string;
  // dir: the worktree's directory, while previews are on; else no action.
  dir?: string;
}) {
  const { t } = useTranslation("panel");
  const change =
    file.change in changeKeys
      ? changeKeys[file.change as keyof typeof changeKeys]
      : undefined;
  const path =
    file.oldPath && file.oldPath !== file.path
      ? t("renamedFrom", { from: file.oldPath, to: file.path })
      : file.path;
  return (
    <section className="dfile" id={id} aria-label={file.path}>
      <h3 className="dfile-h">
        <span className="path" title={path}>
          {path}
        </span>
        {change && (
          <span
            className={`label-pill ${file.change === "deleted" ? "pill-del" : "pill-ok"}`}
          >
            {t(change)}
          </span>
        )}
        <Counts added={file.added} removed={file.removed} />
        {dir !== undefined && htmlPage(file) && (
          <OpenPage sessionId={sessionId} to={pagePath(dir, file.path)} />
        )}
      </h3>
      {file.binary ? (
        <p className="dnote">{t("binary")}</p>
      ) : (
        file.hunks.length > 0 && (
          <div className="diff">
            <table>
              <tbody>
                {file.hunks.map((h, hi) => (
                  <HunkRows key={hi} header={h.header} rows={numberHunk(h)} />
                ))}
              </tbody>
            </table>
          </div>
        )
      )}
      {file.truncated && <p className="dnote">{t("fileTruncated")}</p>}
    </section>
  );
}

function HunkRows({
  header,
  rows,
}: {
  header: string;
  rows: ReturnType<typeof numberHunk>;
}) {
  const cls = { ctx: undefined, add: "a", del: "d", note: "n" } as const;
  const sign = { ctx: "", add: "+", del: "−", note: "" } as const;
  return (
    <>
      <tr className="h">
        <td className="ln" />
        <td className="ln" />
        <td className="sg" />
        <td className="code">{header}</td>
      </tr>
      {rows.map((r, i) => (
        <tr key={i} className={cls[r.kind]}>
          <td className="ln">{r.old !== undefined ? formatLine(r.old) : ""}</td>
          <td className="ln">{r.new !== undefined ? formatLine(r.new) : ""}</td>
          <td className="sg">{sign[r.kind]}</td>
          <td className="code">{r.text}</td>
        </tr>
      ))}
    </>
  );
}

// Line numbers without grouping: a gutter reads 1234, not 1'234.
const formatLine = (n: number) => formatNumber(n, { useGrouping: false });

function DiffBody({
  diff,
  branch,
  sessionId,
  dir,
}: {
  diff: Diff;
  branch: string;
  sessionId: string;
  dir?: string;
}) {
  const { t } = useTranslation("panel");
  const totals = diffTotals(diff.files);
  const jump = (id: string) => {
    const el = document.getElementById(id);
    if (typeof el?.scrollIntoView !== "function") return;
    const reduce =
      typeof window.matchMedia === "function" &&
      window.matchMedia("(prefers-reduced-motion: reduce)").matches;
    el.scrollIntoView({ block: "start", behavior: reduce ? "auto" : "smooth" });
  };
  const fileId = (i: number) => `${PANEL_ID}-f${i}`;
  return (
    <>
      <div className="rp-meta">
        <Icon name="repo" />
        <span className="mono rp-repo">{diff.repo}</span>
        <span title={branch}>
          {t("versus", { branch: shortBranch(branch), base: diff.baseRef })}
        </span>
        <span className="hdr-spacer" />
        <Counts added={totals.added} removed={totals.removed} />
      </div>
      {diff.files.length === 0 ? (
        <p className="rp-empty">
          {t("noChangesAgainst", { base: diff.baseRef })}
        </p>
      ) : (
        <>
          <ul className="dfiles" aria-label={t("filesLabel")}>
            {diff.files.map((f, i) => (
              <li key={f.path}>
                <button type="button" onClick={() => jump(fileId(i))}>
                  <Icon name="file" />
                  <span className="path">{f.path}</span>
                  <Counts added={f.added} removed={f.removed} />
                </button>
              </li>
            ))}
          </ul>
          {diff.files.map((f, i) => (
            <FileDiff
              key={f.path}
              file={f}
              id={fileId(i)}
              sessionId={sessionId}
              dir={dir}
            />
          ))}
        </>
      )}
      {diff.truncated && <p className="dnote">{t("diffTruncated")}</p>}
    </>
  );
}

function PanelError({
  code,
  sandboxState,
  sandboxBusy = false,
  onRetry,
}: {
  code: ErrorCode;
  sandboxState?: SandboxState;
  sandboxBusy?: boolean;
  onRetry: () => void;
}) {
  const { t } = useTranslation("panel");
  const { starting, failed, start } = useSandboxStart(
    `${sandboxState}:${sandboxBusy}`,
  );
  if (code !== "sandbox_unavailable") {
    return (
      <div className="rp-empty" role="alert">
        <p>
          {t("failed")} {t(code, { ns: "errors" })}
        </p>
        <button type="button" className="btn sm" onClick={onRetry}>
          {t("retry")}
        </button>
      </div>
    );
  }
  // A start helps as the session's sandbox notice says (sandboxStartable):
  // never while an operation runs on the sandbox.
  const sb =
    sandboxState === undefined
      ? undefined
      : { state: sandboxState, busy: sandboxBusy };
  const busy = starting || sandboxBusy;
  const startable = sandboxStartable(sb);
  // Starting only for a start or setup; a busy stop is down.
  const comingUp = starting || (sandboxBusy && sandboxState !== "stopping");
  return (
    <div className="rp-empty" role="status">
      <p>{comingUp ? t("sandboxStarting") : t("sandboxDown")}</p>
      {failed && (
        <p className="rp-err" role="alert">
          {t(failed, { ns: "errors" })}
        </p>
      )}
      {!busy && startable && (
        <button type="button" className="btn sm primary" onClick={start}>
          {t("startSandbox")}
        </button>
      )}
      {!busy && !startable && (
        <button type="button" className="btn sm" onClick={onRetry}>
          {t("retry")}
        </button>
      )}
    </div>
  );
}

// WorksIn names the session whose worktree this one works in, linked: that
// one has the diff. A session not in the list (archived) is not named.
function WorksIn({ id, rev }: { id: string; rev: number }) {
  const { t } = useTranslation("panel");
  const titleOf = useSessionTitle();
  // undefined while the list is being read, null: not in it.
  const [owner, setOwner] = useState<SessionSummary | null>();
  useEffect(() => {
    let live = true;
    listSessions().then(
      (l) => {
        if (live) setOwner(l.items.find((s) => s.id === id) ?? null);
      },
      () => {
        // A failed read keeps the name already shown.
        if (live) setOwner((o) => o ?? null);
      },
    );
    return () => {
      live = false;
    };
  }, [id, rev]);
  if (owner === undefined) return null;
  return (
    <p className="rp-empty">
      {owner ? (
        <Trans
          t={t}
          i18nKey="worksIn"
          values={{ title: titleOf(owner) }}
          components={{ owner: <SessionLink id={id}>{null}</SessionLink> }}
        />
      ) : (
        t("worksInUnknown")
      )}
    </p>
  );
}

// ReviewPanel is the session's diff beside the timeline: a switch per
// repository, the changed files with their counts, the unified hunks; rev
// changes ask for the diff again (the refresh button, a turn's end). Previews
// are no part of it: they open in a new tab (preview area). The frame
// (width, overlay, close) is PanelFrame's.
export function ReviewPanel({
  sessionId,
  branch,
  noRepos,
  worksIn,
  worktrees,
  worktreesError,
  repoId,
  onRepo,
  rev,
  onRefresh,
  onClose,
  sandboxState,
  sandboxBusy = false,
  overlay = false,
  narrow = false,
}: {
  sessionId: string;
  branch: string;
  // noRepos: the session has no repository, so it never gets a worktree.
  noRepos: boolean;
  // The session whose worktree this one works in: it has no diff of its own,
  // with or without repositories.
  worksIn?: string;
  // undefined while the session's worktrees are being read.
  worktrees?: Worktree[];
  worktreesError?: ErrorCode;
  repoId?: string;
  onRepo: (repoId: string) => void;
  rev: number;
  onRefresh: () => void;
  onClose: () => void;
  sandboxState?: SandboxState;
  // sandboxBusy: an operation runs on the sandbox now (Sandbox.busy).
  sandboxBusy?: boolean;
  overlay?: boolean;
  narrow?: boolean;
}) {
  const { t } = useTranslation("panel");
  const picked = worktrees?.find((w) => w.repoId === repoId) ?? worktrees?.[0];
  const state = useDiff(sessionId, worksIn ? undefined : picked?.repoId, rev);
  // HTML files open in a tab while previews are on: the session's shared
  // poll reads the ports (not while the sandbox is stopped; off: not set up
  // on this server).
  const previews = usePreviewSession();
  const pagesOn = previews?.sessionId === sessionId && previewsOn(previews);

  const content = () => {
    if (worksIn) return <WorksIn key={worksIn} id={worksIn} rev={rev} />;
    const code = worktreesError ?? state.error;
    if (code) {
      return (
        <PanelError
          // A new sandbox state ends a "starting" (as the sandbox notice).
          key={`${code}:${sandboxState ?? ""}:${sandboxBusy}`}
          code={code}
          sandboxState={sandboxState}
          sandboxBusy={sandboxBusy}
          onRetry={onRefresh}
        />
      );
    }
    if (noRepos) {
      return <p className="rp-empty">{t("noRepo")}</p>;
    }
    if (worktrees !== undefined && worktrees.length === 0) {
      return <p className="rp-empty">{t("noWorktree")}</p>;
    }
    if (state.diff) {
      return (
        <DiffBody
          diff={state.diff}
          branch={branch}
          sessionId={sessionId}
          dir={pagesOn && picked ? worktreeDir(picked) : undefined}
        />
      );
    }
    return (
      <p className="rp-empty" role="status">
        {t("loading")}
      </p>
    );
  };

  const loading = !worksIn && (worktrees === undefined || state.loading);
  return (
    <PanelFrame
      label={t("label")}
      title={t("diff")}
      onClose={onClose}
      overlay={overlay}
      narrow={narrow}
      actions={
        <button
          type="button"
          className="icon-btn"
          aria-label={t("refresh")}
          title={t("refresh")}
          aria-busy={loading}
          onClick={onRefresh}
        >
          <Icon name="reload" className={loading ? "turning" : undefined} />
        </button>
      }
    >
      {worktrees && worktrees.length > 1 && (
        <div
          className="seg repo-seg"
          role="radiogroup"
          aria-label={t("repository")}
          style={{ "--n": worktrees.length } as CSSProperties}
          onKeyDown={(e) => {
            const step =
              e.key === "ArrowRight" || e.key === "ArrowDown"
                ? 1
                : e.key === "ArrowLeft" || e.key === "ArrowUp"
                  ? -1
                  : 0;
            if (step === 0 || !picked) return;
            e.preventDefault();
            const i = worktrees.indexOf(picked);
            const next =
              worktrees[(i + step + worktrees.length) % worktrees.length];
            onRepo(next.repoId);
            e.currentTarget
              .querySelector<HTMLElement>(`[data-repo="${next.repoId}"]`)
              ?.focus();
          }}
        >
          {worktrees.map((w) => (
            <button
              key={w.repoId}
              type="button"
              role="radio"
              data-repo={w.repoId}
              aria-checked={w.repoId === picked?.repoId}
              tabIndex={w.repoId === picked?.repoId ? 0 : -1}
              title={w.repo}
              onClick={() => onRepo(w.repoId)}
            >
              {w.repo.split("/").pop()}
            </button>
          ))}
        </div>
      )}
      {/* A diff that cannot be rendered fails here only: the panel and
          its header stay; a new repository or rev tries again. */}
      <ErrorBoundary
        label={t("panelBroken", { ns: "shell" })}
        resetKey={`${picked?.repoId ?? ""}\n${rev}`}
      >
        {content()}
      </ErrorBoundary>
    </PanelFrame>
  );
}
