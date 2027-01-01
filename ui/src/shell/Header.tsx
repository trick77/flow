import { useRef, useState, type KeyboardEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { sandboxDot, sandboxStale } from "../api";
import type { SandboxState, SandboxStep } from "../api/types.gen";
import type { McpServerState } from "../contract/events.gen";
import { formatNumber } from "../i18n/format";
import { projectBadge } from "./badge";
import { shortBranch } from "./branch";
import { isComposingKey } from "./composingKey";
import { MenuButton } from "./drawer";
import { Icon } from "./Icon";
import { McpChip } from "./McpChip";
import { repoName } from "./repos";
import { useSandboxStep } from "./sandboxStep";
import { useSessionTitle } from "./sessionTitle";
import { useMenu } from "./useMenu";
import "./shell.css";

// Title is the session's title; with onRename a click turns it into a field:
// Enter or leaving it saves, Escape cancels. An empty or unchanged title
// saves nothing. While the title is pending the placeholder shows and the
// field starts on the first message's line (title); only Enter saves it
// unchanged, as the owner's: a click away would take the helper's title (and
// its branch) from the session. A draft left as it started never saves the
// stale line once the helper's title came meanwhile.
function Title({
  title,
  pending,
  onRename,
}: {
  title: string;
  pending: boolean;
  onRename?: (title: string) => void;
}) {
  const shown = useSessionTitle()({ title, titlePending: pending });
  const { t } = useTranslation("shell");
  const [draft, setDraft] = useState<string | null>(null);
  // ended: this edit was finished already. A blur that reaches the field
  // after Escape or Enter, before the re-render, still sees the typed draft
  // (a browser may blur a focused field it removes); only the first finish
  // counts.
  const ended = useRef(false);
  // initial is the draft as the edit began, to tell a typed change.
  const initial = useRef("");
  if (!onRename) return <h2 className="ttl">{shown}</h2>;

  // explicit: Enter, not a blur.
  const done = (save: boolean, explicit = false) => {
    if (ended.current) return;
    ended.current = true;
    const next = draft?.trim() ?? "";
    setDraft(null);
    if (!save || next === "") return;
    if (next !== initial.current.trim()) {
      if (next !== title) onRename(next);
    } else if (explicit && pending && next === title) {
      onRename(next);
    }
  };
  const edit = () => {
    ended.current = false;
    initial.current = title;
    setDraft(title);
  };
  const onKeyDown = (e: KeyboardEvent<HTMLInputElement>) => {
    if (e.key === "Enter" && !isComposingKey(e)) {
      e.preventDefault();
      done(true, true);
    } else if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      done(false);
    }
  };

  if (draft !== null) {
    return (
      <input
        className="ttl ttl-edit"
        aria-label={t("renameLabel")}
        value={draft}
        autoFocus
        onFocus={(e) => e.currentTarget.select()}
        onChange={(e) => setDraft(e.target.value)}
        onKeyDown={onKeyDown}
        onBlur={() => done(true)}
      />
    );
  }
  return (
    <h2 className="ttl">
      <button
        type="button"
        className="ttl-btn"
        title={t("rename")}
        aria-description={t("rename")}
        onClick={edit}
      >
        {shown}
      </button>
    </h2>
  );
}

// sandboxKeys name the sandbox's state as the chip says it.
const sandboxKeys = {
  none: "sandboxChipNone",
  setup: "sandboxChipSetup",
  warm: "sandboxChipWarm",
  stopping: "sandboxChipStopping",
  stopped: "sandboxChipStopped",
  failed: "sandboxChipFailed",
} as const satisfies Record<SandboxState, string>;

// sandboxLabelKey names the sandbox as the chip says it: setup and stopping
// with nothing running did not finish, as the Settings page says.
export function sandboxLabelKey(state: SandboxState, busy: boolean) {
  if (sandboxStale({ state, busy })) {
    return state === "setup" ? "sandboxChipSetupStale" : "sandboxChipStopStale";
  }
  return sandboxKeys[state] ?? "sandboxChipNone";
}

// SandboxChip is the one sandbox's state in the Projects and Settings page
// headers, labelled (a dot alone says nothing); on phones only the dot stays
// (CSS), its title and spoken text keep the label. While a step runs (step,
// stepRepo) its title and its spoken text name it after the label.
export function SandboxChip({
  state,
  busy = false,
  step,
  stepRepo,
}: {
  state: SandboxState;
  busy?: boolean;
  step?: SandboxStep;
  stepRepo?: string;
}) {
  const { t } = useTranslation("shell");
  const stepText = useSandboxStep()({ step, stepRepo });
  const label = t(sandboxLabelKey(state, busy));
  const full = stepText
    ? t("sandboxChipWithStep", { label, step: stepText })
    : label;
  return (
    <span
      className={`chip sbx-chip tone-${sandboxDot({ state, busy })}`}
      title={full}
    >
      <span className="chip-dot" aria-hidden="true" />
      <span className="txt" aria-hidden="true">
        {label}
      </span>
      <span className="sr">{full}</span>
    </span>
  );
}

// RepoEntry is one repository of a session as the repos menu lists it: from
// the session's worktrees when they could be read, else just its name.
export interface RepoEntry {
  repoId?: string;
  name: string;
  path?: string;
}

// ReposMenu is the chip of a session working in several repositories and
// its menu: each repository with its worktree; choosing one opens
// its diff (onOpen). Up and Down move, Escape closes.
function ReposMenu({
  branch,
  repos,
  onOpen,
}: {
  branch: string;
  repos: RepoEntry[];
  onOpen?: (repoId: string) => void;
}) {
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, button, onKeyDown } = useMenu();
  const n = formatNumber(repos.length);

  return (
    <div className="repos-wrap" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className="chip chip-btn"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={t("reposLabel", { count: repos.length, n })}
        onClick={() => setOpen((o) => !o)}
      >
        <Icon name="stack" />
        <span className="txt">
          {t("repoCount", { count: repos.length, n })}
        </span>
        <Icon name="chevDown" />
      </button>
      {open && (
        <div
          className="pop down repos-pop"
          role="menu"
          aria-label={t("reposMenu")}
          ref={menu}
        >
          <div className="pop-h">
            {t("reposOnBranch")}{" "}
            <span className="mono" title={branch}>
              {shortBranch(branch)}
            </span>
          </div>
          {repos.map((r) => {
            const id = r.repoId;
            const sub = r.path ?? t("repoNoWorktree");
            return (
              <button
                key={id ?? r.name}
                type="button"
                className="opt"
                role="menuitem"
                aria-disabled={!id || !onOpen ? true : undefined}
                onClick={() => {
                  if (!id || !onOpen) return;
                  setOpen(false);
                  onOpen(id);
                }}
              >
                <span className="mono-badge" aria-hidden="true">
                  {projectBadge(repoName(r.name))}
                </span>
                <span className="grow">
                  <span className="t">
                    <span className="nm">{r.name}</span>
                  </span>
                  <span className="d">{sub}</span>
                </span>
              </button>
            );
          })}
          {onOpen && repos.some((r) => r.repoId) && (
            <>
              <div className="pop-sep" role="separator" />
              <div className="pop-h">{t("reposHint")}</div>
            </>
          )}
        </div>
      )}
    </div>
  );
}

// Header: the crumb "project / title", with the session's repository between
// them where the project has several (a child's has its main session's title
// between them), the branch chip, the repos menu and, at the right, the MCP
// chip while a server is broken and the session toggles (actions). The sandbox serves every
// session: its state is in the sidebar, not here. With onRename the title
// can be edited in place. On narrow screens the menu button opening the
// sidebar comes first.
export function Header({
  project,
  repo,
  scratch = false,
  main,
  title,
  titlePending = false,
  branch = "",
  branchChip = true,
  actions,
  onRename,
  repos,
  onOpenRepo,
  spec,
  mcp,
}: {
  // mcp: the session's MCP servers as last reported (McpChip).
  mcp?: readonly McpServerState[];
  // spec: where a spec stands (a spec session's own, or the one a build
  // works by), after the title (SpecMark).
  spec?: ReactNode;
  project?: string;
  // repo: the one repository the session works in, of a project with
  // several.
  repo?: string;
  // scratch: the project is a scratch project; the pill shows the kind,
  // the project's name only in its tooltip.
  scratch?: boolean;
  // main: the main session of the child shown; onOpen opens it.
  main?: { title: string; onOpen: () => void };
  title: string;
  // titlePending: the helper model still names the session (useSessionTitle).
  titlePending?: boolean;
  branch?: string;
  // branchChip: false where the page below names the branch (the factory
  // view); the repos menu still says it.
  branchChip?: boolean;
  actions?: ReactNode;
  onRename?: (title: string) => void;
  // repos: the session's repositories; the menu shows for more than one.
  repos?: RepoEntry[];
  onOpenRepo?: (repoId: string) => void;
}) {
  const { t } = useTranslation("shell");
  const reposMenu = repos && repos.length > 1 && (
    <ReposMenu branch={branch} repos={repos} onOpen={onOpenRepo} />
  );
  return (
    <header className="hdr">
      <MenuButton />
      <div className="crumb">
        {project && (
          <>
            {scratch ? (
              <span className="proj kind-pill" title={project}>
                {t("scratchKind", { ns: "sidebar" })}
              </span>
            ) : (
              <span className="proj">{project}</span>
            )}
            <span className="sep" aria-hidden="true">
              {t("crumbSeparator")}
            </span>
          </>
        )}
        {repo && (
          <>
            <span className="crumb-repo mono" title={repo}>
              {repo}
            </span>
            <span className="sep" aria-hidden="true">
              {t("crumbSeparator")}
            </span>
          </>
        )}
        {main && (
          <>
            <button
              type="button"
              className="main-ttl"
              title={t("openMain", { title: main.title })}
              onClick={main.onOpen}
            >
              {main.title}
            </button>
            <span className="sep" aria-hidden="true">
              {t("crumbSeparator")}
            </span>
          </>
        )}
        <Title title={title} pending={titlePending} onRename={onRename} />
        {spec}
      </div>
      {branchChip && branch !== "" && (
        <span className="chip branch-chip" title={branch}>
          <Icon name="branch" />
          <span className="sr-only">{t("branch")} </span>
          <span className="mono">{shortBranch(branch)}</span>
        </span>
      )}
      {branchChip && reposMenu}
      <span className="hdr-spacer" />
      {/* Right of the spacer: a popover that opens to the left would be cut
          off beside a short title. */}
      {!branchChip && reposMenu}
      <McpChip servers={mcp} />
      {actions}
    </header>
  );
}
