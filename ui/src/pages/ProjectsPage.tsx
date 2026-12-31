import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type MouseEvent,
} from "react";
import { useTranslation } from "react-i18next";

import {
  activateProjectMcpServer,
  addProjectRepo,
  ApiError,
  deactivateProjectMcpServer,
  deleteProject,
  errorCode,
  getProject,
  listMcpServers,
  removeProjectRepo,
  retrySetup,
  updateProject,
} from "../api";
import type {
  DeployProjectTarget,
  ErrorCode,
  McpServer,
  Project,
  ProjectColor,
  ProjectRepo,
  Sandbox,
} from "../api/types.gen";
import {
  deployKey,
  DeploySummary,
  DeployTable,
  needsOwner,
  useDeploys,
  type Deploys,
} from "../deploy";
import { DeleteRulesNote } from "../egress/DeleteRulesNote";
import { formatDate, formatNumber, LOCALE } from "../i18n/format";
import "../i18n/lazy/mcp";
import "../i18n/lazy/projects";
import "../i18n/lazy/settings";
import { clear, showFailure } from "../notify";
import { BADGE_COLORS, badgeColor, Icon, projectBadge } from "../shell";
import { useSandboxStep } from "../shell/sandboxStep";
import { RelativeTime } from "../sidebar/RelativeTime";
import { isScratch } from "../sidebar/scratch";
import type { Answer } from "../sidebar/useSessions";
import { AddProject, useGitHubSource } from "./AddProject";
import { DefaultModelSelect } from "./DefaultModelField";
import { repoKey } from "./github";
import { Page } from "./Page";
import {
  RepoByName,
  RepoChips,
  RepoPicker,
  type ChosenRepo,
} from "./RepoPicker";
import { FlakyList, FlakyValue, useFlakyTests } from "./FlakyTests";
import { SetupLog } from "./SetupLog";

// ProjectsPage lists the projects with their setup state and creates,
// renames, retries the setup of and deletes them. They all run in the one
// sandbox, whose controls live in Settings; the header's chip shows its
// state. The list is the app's (kept by the app event stream). A creation's,
// a deletion's and a change's answer go to onEvent at once, a change's naming
// the fields it set; the setup state comes from the stream alone (an answer
// may be older than an event the stream has shown already).
export function ProjectsPage({
  projects,
  openSessions = {},
  lastActivity = {},
  loaded,
  error,
  onEvent,
  sandbox,
  onBack,
}: {
  projects: Project[];
  // openSessions counts the sessions not archived per project id.
  openSessions?: Record<string, number>;
  // lastActivity is when one of them was last active, per project id.
  lastActivity?: Record<string, string>;
  loaded: boolean;
  error: ErrorCode | null;
  onEvent: (e: Answer) => void;
  sandbox?: Sandbox;
  onBack?: () => void;
}) {
  const { t } = useTranslation("projects");
  const [adding, setAdding] = useState(false);
  const mcpServers = useMcpServers();
  const deploys = useDeploys();
  const { standard, scratch } = useMemo(
    () => projectGroups(projects),
    [projects],
  );
  const row = (p: Project) => (
    <ProjectRow
      key={p.id}
      project={p}
      open={openSessions[p.id] ?? 0}
      activeAt={lastActivity[p.id]}
      onEvent={onEvent}
      sandbox={sandbox}
      mcpServers={mcpServers}
      deploys={deploys}
    />
  );
  return (
    <Page
      title={t("title")}
      lead={t("lead")}
      onBack={onBack}
      sandbox={sandbox}
      action={
        !adding && (
          <button
            type="button"
            className="btn primary"
            onClick={() => setAdding(true)}
          >
            <Icon name="plus" />
            {t("add")}
          </button>
        )
      }
    >
      {adding && (
        <AddProject
          onClose={() => setAdding(false)}
          onCreated={(p) => {
            onEvent({ kind: "project.updated", project: p, projectId: p.id });
            setAdding(false);
          }}
        />
      )}
      {error ? (
        <p className="page-error" role="alert">
          {t("loadFailed")} {t(error, { ns: "errors" })}
        </p>
      ) : loaded && projects.length === 0 && !adding ? (
        <div className="page-note">
          <p>{t("empty")}</p>
          <p>{t("emptyHint")}</p>
        </div>
      ) : (
        // One keyed list for both groups, the divider a full row: a scratch
        // project given a repository changes group but keeps its row (an open
        // editor stays open). Keys hold only within one array, so two maps
        // would remount it.
        projects.length > 0 && (
          <div className="plist">
            {/* Each row names its values itself, unseen (.prow-lab). */}
            <div className="plist-cols" aria-hidden="true">
              <span>{t("colProject")}</span>
              <span className="prow-open">{t("openCount")}</span>
              <span>{t("lastActivity")}</span>
              <span>{t("flaky")}</span>
              <span>{t("colDeploy")}</span>
            </div>
            {[
              ...standard.map(row),
              ...(standard.length > 0 && scratch.length > 0
                ? [<hr key="sep" className="plist-sep" />]
                : []),
              ...scratch.map(row),
            ]}
          </div>
        )
      )}
    </Page>
  );
}

// The locale pinned: the browser's and the tests' default would order
// differently.
const byName = new Intl.Collator(LOCALE, {
  sensitivity: "base",
  numeric: true,
});

// projectGroups: the standard projects by name, the scratch projects newest
// first.
function projectGroups(projects: readonly Project[]): {
  standard: Project[];
  scratch: Project[];
} {
  const standard = projects
    .filter((p) => !isScratch(p))
    .sort((a, b) => byName.compare(a.name, b.name) || a.id.localeCompare(b.id));
  const scratch = projects
    .filter(isScratch)
    .sort(
      (a, b) =>
        Date.parse(b.createdAt) - Date.parse(a.createdAt) ||
        a.id.localeCompare(b.id),
    );
  return { standard, scratch };
}

const colorKeys = {
  auto: "colorAuto",
  clay: "colorClay",
  amber: "colorAmber",
  olive: "colorOlive",
  green: "colorGreen",
  teal: "colorTeal",
  blue: "colorBlue",
  purple: "colorPurple",
  rose: "colorRose",
} as const satisfies Record<ProjectColor, string>;

// ColorPicker is the badge colour as a radio group of swatches: auto first
// (the derived colour, outlined dashed), then the eight. Left, Right, Up and
// Down move the choice as in any radio group.
function ColorPicker({
  project,
  value,
  onChange,
}: {
  project: Project;
  value: ProjectColor;
  onChange: (c: ProjectColor) => void;
}) {
  const { t } = useTranslation("projects");
  const options: ProjectColor[] = ["auto", ...BADGE_COLORS];
  const auto = badgeColor({ id: project.id });
  const onKeyDown = (e: KeyboardEvent<HTMLSpanElement>) => {
    const step =
      e.key === "ArrowRight" || e.key === "ArrowDown"
        ? 1
        : e.key === "ArrowLeft" || e.key === "ArrowUp"
          ? -1
          : 0;
    if (step === 0) return;
    e.preventDefault();
    const at = Math.max(0, options.indexOf(value));
    const next = options[(at + step + options.length) % options.length];
    onChange(next);
    e.currentTarget
      .querySelector<HTMLElement>(`[data-color="${next}"]`)
      ?.focus();
  };
  return (
    <span
      className="swatches"
      role="radiogroup"
      aria-label={t("colorLabel")}
      onKeyDown={onKeyDown}
    >
      {options.map((c) => {
        const shown = c === "auto" ? auto : c;
        const label = t(colorKeys[c]);
        return (
          <button
            key={c}
            type="button"
            role="radio"
            data-color={c}
            className={
              `swatch bc-${shown}` + (c === "auto" ? " swatch-auto" : "")
            }
            aria-checked={value === c}
            aria-label={label}
            title={label}
            tabIndex={value === c ? 0 : -1}
            onClick={() => onChange(c)}
          />
        );
      })}
    </span>
  );
}

// ProjectRow is one project. Its head says how it stands (open sessions, flaky
// tests, what runs of it, its setup state). Under it open its deploy targets,
// its flaky tests, and behind Edit, in the targets' place, what is set once:
// the name, the repositories, the default model, the badge colour, the MCP
// servers and Delete, which asks first. A failed setup shows which
// repositories failed, their setup log and a retry; a running one its setup
// log as it grows and, while the sandbox works on one of its repositories, the
// step it runs.
function ProjectRow({
  project,
  open,
  activeAt,
  onEvent,
  sandbox,
  mcpServers,
  deploys,
}: {
  project: Project;
  open: number;
  activeAt?: string;
  onEvent: (e: Answer) => void;
  sandbox?: Sandbox;
  mcpServers: McpListed;
  deploys: Deploys;
}) {
  const { t } = useTranslation("projects");
  const stepOf = useSandboxStep();
  // sending: this row's own request is under way.
  const [sending, setSending] = useState(false);
  const [confirm, setConfirm] = useState(false);
  const setup = project.setup.state;
  const setupFailed = setup === "failed";
  // retried: a retry was accepted; its button stays off until the stream
  // shows the setup state it brought.
  const [retried, setRetried] = useState(false);
  const [retriedFrom, setRetriedFrom] = useState(setup);
  if (setup !== retriedFrom) {
    setRetriedFrom(setup);
    setRetried(false);
  }
  const failedRepos = project.setup.repos
    .filter((r) => r.state === "failed")
    .map((r) => r.repo);
  // The sandbox's setup log holds every project's; the row shows this one's.
  const setupOf = {
    name: project.name,
    repos: project.repos.map((r) => r.fullName),
  };
  const [showLog, setShowLog] = useState(false);
  const flaky = useFlakyTests(project.id);
  const [showFlaky, setShowFlaky] = useState(false);
  const setupRunning = setup === "running";
  if (showLog && !setupFailed && !setupRunning) setShowLog(false);
  const [renaming, setRenaming] = useState(false);
  const [editingRepos, setEditingRepos] = useState(false);
  // editing: the row shows its settings, in the place of its targets.
  const [editing, setEditing] = useState(false);
  const toggleEdit = () => {
    setEditing((e) => !e);
    setRenaming(false);
    setEditingRepos(false);
    setConfirm(false);
  };
  const targets = (deploys.listed?.targets ?? []).filter(
    (d) => d.projectId === project.id,
  );
  // The targets open by themselves once one needs the owner, and stay: they
  // would close under the pointer when the deploy just clicked is through. The
  // owner's own choice holds over that until the page is left. Remembered
  // targets open nothing: their deploy may be through since.
  const needs =
    deploys.own &&
    targets.some((d) => needsOwner(d, deploys.runs[deployKey(d)]));
  const [needed, setNeeded] = useState(needs);
  if (needs && !needed) setNeeded(true);
  const [choice, setChoice] = useState<boolean | null>(null);
  const showTargets = targets.length > 0 && !editing && (choice ?? needed);
  // While the settings are open the chevron brings the targets back in their
  // place, but not over a form or a question open in them: it would be lost.
  const settingsHeld = renaming || editingRepos || confirm;
  const toggleTargets = () => {
    if (editing) toggleEdit();
    setChoice(!showTargets);
  };
  // The whole head is the chevron's target, but for its own controls. Not
  // while the settings are open: a stray click would close them.
  const headToggles = targets.length > 0 && !editing;
  const onHead = (e: MouseEvent<HTMLElement>) => {
    if (headToggles && !(e.target as Element).closest("button"))
      toggleTargets();
  };
  // The step the sandbox runs for this project (another project may hold
  // the same repository): a checkout runs while no repository's setup is
  // running yet, so the setup state does not gate it.
  const stepText =
    (sandbox?.step === "checkout" || sandbox?.step === "setup_script") &&
    sandbox.stepProject === project.id
      ? stepOf(sandbox)
      : null;

  const run = (slot: string, call: () => Promise<void>) => {
    clear(slot);
    setSending(true);
    setConfirm(false);
    call().then(
      () => setSending(false),
      (err: unknown) => {
        const code = errorCode(err);
        showFailure(
          slot,
          code === "project_has_sessions" && open > 0
            ? t("openSessions", { count: open, n: formatNumber(open) })
            : { code },
        );
        setSending(false);
      },
    );
  };
  // The answer is no setup state to show: project.updated on the stream
  // brings the one the retry starts.
  const retry = () =>
    run(`project-retry-${project.id}`, () =>
      retrySetup(project.id).then(() => setRetried(true)),
    );
  const remove = () =>
    run(`project-delete-${project.id}`, () =>
      deleteProject(project.id).then(() =>
        onEvent({ kind: "project.removed", projectId: project.id }),
      ),
    );
  // The default model saves on change. The select stays enabled while saving:
  // a closed native select commits every arrow-key step, and disabling it
  // would take the focus away. wantedModel is the value the owner wants while
  // a save is under way; otherwise the select shows the stored one (the
  // stream keeps it current). One request at a time: when its answer comes
  // and the owner has picked another meanwhile, that one is sent next; only
  // the last answer is handed on. A refusal ends the chain, shows the stored
  // value again and says why in a notice.
  const [wantedModel, setWantedModel] = useState<string | null>(null);
  const wanted = useRef<string | null>(null);
  const inFlight = useRef(false);
  // stored is the default the list holds now, read when a request is sent.
  const stored = useRef(project.defaultModel);
  useEffect(() => {
    stored.current = project.defaultModel;
  }, [project.defaultModel]);
  const modelSlot = `project-model-${project.id}`;
  const sendModel = (v: string) => {
    clear(modelSlot);
    inFlight.current = true;
    const was = stored.current;
    updateProject(project.id, { defaultModel: v }).then(
      (p) => {
        if (wanted.current !== null && wanted.current !== v) {
          sendModel(wanted.current);
          return;
        }
        inFlight.current = false;
        wanted.current = null;
        setWantedModel(null);
        onEvent({
          kind: "project.updated",
          project: p,
          projectId: p.id,
          set: ["defaultModel"],
          was: { defaultModel: was },
        });
      },
      (err: unknown) => {
        inFlight.current = false;
        wanted.current = null;
        setWantedModel(null);
        showFailure(modelSlot, { code: errorCode(err) });
      },
    );
  };
  const chooseModel = (v: string) => {
    wanted.current = v;
    setWantedModel(v);
    if (!inFlight.current) sendModel(v);
  };

  // The badge colour saves on choice, as the default model does: the choice
  // shows at once (swatch and badge), arrow keys step from it, one request
  // at a time and the latest choice sent after it, never the same value
  // twice in a row. A refused request with a newer choice waiting sends that
  // one; with none, the stored colour shows again and a notice says why.
  const storedColorOf = (p: Project): ProjectColor => p.color ?? "auto";
  const [wantedColor, setWantedColor] = useState<ProjectColor | null>(null);
  const wantedC = useRef<ProjectColor | null>(null);
  const colorInFlight = useRef(false);
  const storedColor = useRef(storedColorOf(project));
  useEffect(() => {
    storedColor.current = project.color ?? "auto";
  }, [project.color]);
  const colorSlot = `project-color-${project.id}`;
  const sendColor = (c: ProjectColor) => {
    clear(colorSlot);
    colorInFlight.current = true;
    const was = storedColor.current;
    updateProject(project.id, { color: c }).then(
      (p) => {
        if (wantedC.current !== null && wantedC.current !== c) {
          sendColor(wantedC.current);
          return;
        }
        colorInFlight.current = false;
        wantedC.current = null;
        setWantedColor(null);
        onEvent({
          kind: "project.updated",
          project: p,
          projectId: p.id,
          set: ["color"],
          was: { color: was },
        });
      },
      (err: unknown) => {
        // A newer choice waits: it is the one the owner wants, send it.
        if (wantedC.current !== null && wantedC.current !== c) {
          sendColor(wantedC.current);
          return;
        }
        colorInFlight.current = false;
        wantedC.current = null;
        setWantedColor(null);
        showFailure(colorSlot, { code: errorCode(err) });
      },
    );
  };
  const chooseColor = (c: ProjectColor) => {
    if (c === (wantedC.current ?? storedColor.current)) return;
    wantedC.current = c;
    setWantedColor(c);
    if (!colorInFlight.current) sendColor(c);
  };
  const shownColor = wantedColor ?? storedColorOf(project);

  const editLabel = t(editing ? "editDoneOf" : "editOf", {
    name: project.name,
  });
  const badge = projectBadge(project.name);
  const color = badgeColor({ ...project, color: shownColor });
  return (
    <article className="prow" aria-label={project.name}>
      <div
        className={[
          "prow-h",
          targets.length > 0 && "has-dep",
          headToggles && "tog",
        ]
          .filter(Boolean)
          .join(" ")}
        onClick={onHead}
      >
        <div className="prow-id">
          <span
            className={color ? `pbadge bc-${color}` : "pbadge"}
            aria-hidden="true"
          >
            {badge}
          </span>
          <div className="nm">
            <div className="prow-name">
              <h2 className="name">{project.name}</h2>
              {setupRunning && (
                <span className="sbx busy" role="status">
                  {t("setupRunningLabel")}
                </span>
              )}
              {setupFailed && (
                <span className="sbx failed" role="status">
                  {t("setupFailedLabel")}
                </span>
              )}
            </div>
            {project.repos.length > 0 && (
              <div className="repo">
                {project.repos.length === 1
                  ? project.repos[0].fullName
                  : t("repoCount", {
                      count: project.repos.length,
                      n: formatNumber(project.repos.length),
                    })}
              </div>
            )}
          </div>
        </div>
        <div className="prow-dep">
          <span className="prow-lab">{t("colDeploy")}</span>
          <ProjectDeploys targets={targets} deploys={deploys} />
        </div>
        <div className="prow-open">
          <span className="prow-lab">{t("openCount")}</span>
          <span className="prow-wide">{formatNumber(open)}</span>
          <span className="prow-narrow">
            {t("openShort", { n: formatNumber(open) })}
          </span>
        </div>
        <div className="prow-at">
          {activeAt !== undefined && (
            <>
              <span className="prow-lab">{t("lastActivity")}</span>
              <span>
                <RelativeTime at={activeAt} />
              </span>
            </>
          )}
        </div>
        <div className="prow-flaky">
          <span className="prow-lab">{t("flaky")}</span>
          <span>
            <FlakyValue
              state={flaky}
              open={showFlaky}
              onToggle={() => setShowFlaky((s) => !s)}
              name={project.name}
            />
          </span>
        </div>
        <div className="prow-act">
          <button
            type="button"
            className="icon-btn"
            aria-expanded={editing}
            // The open form has a Save and a Cancel of its own.
            disabled={renaming}
            aria-label={editLabel}
            title={editLabel}
            onClick={toggleEdit}
          >
            <Icon name={editing ? "check" : "edit"} />
          </button>
          {targets.length > 0 && (
            <button
              type="button"
              className="icon-btn"
              aria-expanded={showTargets}
              disabled={settingsHeld}
              aria-label={t("targetsOf", { name: project.name })}
              title={t("targetsOf", { name: project.name })}
              onClick={toggleTargets}
            >
              <Icon name={showTargets ? "chevDown" : "chevRight"} />
            </button>
          )}
        </div>
      </div>

      {(setupFailed || setupRunning || stepText) && (
        <div className="prow-b">
          <div className="prow-setup">
            {setupFailed && (
              <p className="prow-err">
                {failedRepos.length > 0
                  ? t("setupFailed", { repos: failedRepos.join(", ") })
                  : t("setupFailedAny")}
              </p>
            )}
            {(stepText || setupRunning) && (
              <p className="prow-busy">{stepText ?? t("setupRunningNote")}</p>
            )}
            {(setupFailed || setupRunning) && (
              <div className="row-inline">
                {setupFailed && (
                  <button
                    type="button"
                    className="btn sm"
                    disabled={sending || retried}
                    onClick={retry}
                  >
                    <Icon name="reload" />
                    {t("retrySetup")}
                  </button>
                )}
                <button
                  type="button"
                  className="btn sm ghost"
                  aria-expanded={showLog}
                  onClick={() => setShowLog((s) => !s)}
                >
                  <Icon name="list" />
                  {showLog ? t("hideSetupLog") : t("setupLog")}
                </button>
              </div>
            )}
          </div>
          {showLog && <SetupLog project={setupOf} live={setupRunning} />}
        </div>
      )}
      {showFlaky && flaky.kind === "ready" && flaky.tests.length > 0 && (
        <div className="prow-b">
          <FlakyList
            tests={flaky.tests}
            repos={project.repos.length > 1}
            name={project.name}
          />
        </div>
      )}
      {showTargets && (
        <div className="prow-b">
          <DeployTable targets={targets} deploys={deploys} />
        </div>
      )}
      {editing && (
        <div className="prow-b">
          <div className="pset">
            <div className="pset-col">
              <div>
                <div className="pset-lab">{t("name")}</div>
                {renaming ? (
                  <RenameForm
                    project={project}
                    onDone={(p, was) => {
                      if (p)
                        onEvent({
                          kind: "project.updated",
                          project: p,
                          projectId: p.id,
                          set: ["name", "kind"],
                          was,
                        });
                      setRenaming(false);
                    }}
                  />
                ) : (
                  <div className="pset-val">
                    <span className="pset-name">{project.name}</span>
                    <button
                      type="button"
                      className="btn sm ghost"
                      aria-label={t("rename", { name: project.name })}
                      title={t("rename", { name: project.name })}
                      onClick={() => setRenaming(true)}
                    >
                      <Icon name="edit" />
                    </button>
                  </div>
                )}
              </div>
              <div>
                <div className="pset-lab">{t("repos")}</div>
                {editingRepos ? (
                  <RepoEditor
                    project={project}
                    onEvent={onEvent}
                    onDone={() => setEditingRepos(false)}
                  />
                ) : (
                  <div className="prepos-row">
                    {project.repos.length === 0 ? (
                      <p className="prepos prepos-empty">{t("reposEmpty")}</p>
                    ) : (
                      <ul
                        className="prepos"
                        aria-label={t("reposIn", { name: project.name })}
                      >
                        {project.repos.map((r) => (
                          <li key={r.id} className="chip">
                            <Icon name="repo" />
                            <span className="mono">{r.fullName}</span>
                          </li>
                        ))}
                      </ul>
                    )}
                    <button
                      type="button"
                      className="btn sm ghost"
                      aria-label={t("reposEdit", { name: project.name })}
                      title={t("reposEdit", { name: project.name })}
                      onClick={() => setEditingRepos(true)}
                    >
                      <Icon name="edit" />
                    </button>
                  </div>
                )}
              </div>
            </div>
            <div className="pset-col">
              <div>
                <div className="pset-lab">{t("defaultModel")}</div>
                <div className="pset-model">
                  <DefaultModelSelect
                    size="sm"
                    aria-label={t("defaultModelLabel", { name: project.name })}
                    noneLabel={t("defaultModelNone")}
                    value={wantedModel ?? project.defaultModel}
                    onChange={chooseModel}
                  />
                </div>
              </div>
              <div>
                <div className="pset-lab">{t("colorLabel")}</div>
                <ColorPicker
                  project={project}
                  value={shownColor}
                  onChange={chooseColor}
                />
              </div>
              <div>
                <div className="pset-lab">{t("created")}</div>
                <div>{formatDate(new Date(project.createdAt))}</div>
              </div>
            </div>
            <div className="pset-col">
              <ProjectMcpServers project={project} listed={mcpServers} />
            </div>
            <div className="pset-foot">
              {confirm ? (
                <div
                  className="confirm"
                  role="alertdialog"
                  aria-label={project.name}
                >
                  {t("confirmDelete", { name: project.name })}
                  <DeleteRulesNote projectId={project.id} name={project.name} />
                  <div className="row-inline">
                    <button
                      type="button"
                      className="btn sm danger"
                      onClick={remove}
                    >
                      {t("confirmDeleteAction")}
                    </button>
                    <button
                      type="button"
                      className="btn sm ghost"
                      onClick={() => setConfirm(false)}
                    >
                      {t("cancel")}
                    </button>
                  </div>
                </div>
              ) : (
                <button
                  type="button"
                  className="btn sm ghost"
                  disabled={sending}
                  onClick={() => setConfirm(true)}
                >
                  <Icon name="trash" />
                  {t("delete")}
                </button>
              )}
            </div>
          </div>
        </div>
      )}
    </article>
  );
}

// ProjectDeploys is what of the project runs on the deploy servers beside what
// is released, in short. Nothing while it is being read.
function ProjectDeploys({
  targets,
  deploys,
}: {
  targets: readonly DeployProjectTarget[];
  deploys: Deploys;
}) {
  const { t } = useTranslation("deploy");
  const { listed, failed } = deploys;
  if (!listed)
    return failed ? <p className="prow-unread">{t("loadFailed")}</p> : null;
  const unasked = listed.failed.length > 0;
  return (
    <>
      {/* The server not asked may run some of it: no dash for none. */}
      {(targets.length > 0 || !unasked) && (
        <DeploySummary targets={targets} deploys={deploys} />
      )}
      {unasked && <p className="prow-unread">{t("unasked")}</p>}
    </>
  );
}

type McpListed =
  | { kind: "loading" }
  | { kind: "failed" }
  | { kind: "ready"; servers: McpServer[] };

const NO_IDS: string[] = [];

// useMcpServers reads the central MCP servers once for the page: every row
// offers the same ones.
function useMcpServers(): McpListed {
  const [listed, setListed] = useState<McpListed>({ kind: "loading" });
  useEffect(() => {
    let live = true;
    listMcpServers().then(
      (answer) => {
        if (live) setListed({ kind: "ready", servers: answer.servers });
      },
      () => {
        if (live) setListed({ kind: "failed" });
      },
    );
    return () => {
      live = false;
    };
  }, []);
  return listed;
}

// ProjectMcpServers switches the central MCP servers on and off in a
// project, a checkbox each; its sessions get a change at their next agent
// start. A switch saves on change, as the default model does: the choice
// shows at once, one request per server at a time and the latest choice sent
// after it. The answer carries no project, and the stream's project.updated
// brings the ids: until it does, the choice the server took stays shown. A
// refusal with no newer choice waiting shows the stored state again and says
// why in a notice. The signal settings' server is not offered: the signal
// sessions load it whatever the project. Active here all the same, it stays
// listed, with a hint, until the ids no longer hold it.
function ProjectMcpServers({
  project,
  listed,
}: {
  project: Project;
  listed: McpListed;
}) {
  const { t } = useTranslation("mcp");
  const uid = useId();
  // A project from a server before MCP servers lacks the ids: none. One
  // shared empty list, or every render would see new ids.
  const ids = project.mcpServerIds ?? NO_IDS;
  // chosen: per server, the state the owner chose that the project's ids do
  // not show yet.
  const [chosen, setChosen] = useState<Record<string, boolean>>({});
  // New ids from the stream settle every choice they confirm.
  const [seenIds, setSeenIds] = useState(ids);
  if (seenIds !== ids) {
    setSeenIds(ids);
    setChosen((c) => {
      const left = Object.entries(c).filter(
        ([id, on]) => ids.includes(id) !== on,
      );
      return left.length === Object.keys(c).length
        ? c
        : Object.fromEntries(left);
    });
  }
  const wanted = useRef(new Map<string, boolean>());
  const inFlight = useRef(new Set<string>());

  const send = (serverId: string, on: boolean) => {
    const slot = `project-mcp-${project.id}-${serverId}`;
    clear(slot);
    inFlight.current.add(serverId);
    const call = on ? activateProjectMcpServer : deactivateProjectMcpServer;
    const settle = () => {
      const w = wanted.current.get(serverId);
      if (w !== undefined && w !== on) {
        send(serverId, w);
        return false;
      }
      inFlight.current.delete(serverId);
      wanted.current.delete(serverId);
      return true;
    };
    call(project.id, serverId).then(
      () => {
        settle();
      },
      (err: unknown) => {
        if (!settle()) return;
        setChosen((c) => {
          const rest = { ...c };
          delete rest[serverId];
          return rest;
        });
        showFailure(slot, { code: errorCode(err) });
      },
    );
  };
  const choose = (serverId: string, on: boolean) => {
    wanted.current.set(serverId, on);
    setChosen((c) => ({ ...c, [serverId]: on }));
    if (!inFlight.current.has(serverId)) send(serverId, on);
  };

  if (listed.kind === "loading") return null;
  const servers =
    listed.kind === "ready"
      ? listed.servers.filter((s) => !s.signalServer || ids.includes(s.id))
      : [];
  return (
    <div
      className="pset-mcp"
      role="group"
      aria-label={t("projectGroup", { name: project.name })}
    >
      <div className="pset-lab">{t("projectLabel")}</div>
      {listed.kind === "failed" ? (
        <p className="pset-mcp-none">{t("projectLoadFailed")}</p>
      ) : servers.length === 0 ? (
        <p className="pset-mcp-none">{t("projectEmpty")}</p>
      ) : (
        <ul>
          {servers.map((s) => (
            <li key={s.id}>
              <label className="check">
                <input
                  type="checkbox"
                  aria-label={s.name}
                  aria-describedby={
                    s.signalServer
                      ? `${uid}-${s.id} ${uid}-${s.id}-signal`
                      : `${uid}-${s.id}`
                  }
                  checked={chosen[s.id] ?? ids.includes(s.id)}
                  onChange={(e) => choose(s.id, e.target.checked)}
                />
                <span className="box" aria-hidden="true">
                  <Icon name="check" />
                </span>
                <span className="grow">
                  <span className="t">{s.name}</span>
                  <span className="d" id={`${uid}-${s.id}`} title={s.url}>
                    {s.url}
                  </span>
                  {s.signalServer && (
                    <span className="d" id={`${uid}-${s.id}-signal`}>
                      {t("projectSignal")}
                    </span>
                  )}
                </span>
              </label>
            </li>
          ))}
        </ul>
      )}
    </div>
  );
}

type RepoFailure = "invalidRepos" | "notFoundPublic" | { code: ErrorCode };

// repoFailure is the sentence for a refused add or removal: the field's own
// where the API names one, else the code's. github_not_connected on an add
// means it was not found as a public one.
function repoFailure(err: unknown): RepoFailure {
  if (err instanceof ApiError) {
    if (err.field === "fullName" && err.code === "invalid_request") {
      return "invalidRepos";
    }
    if (err.code === "github_not_connected") return "notFoundPublic";
  }
  return { code: errorCode(err) };
}

// RepoEditor edits a project's repositories in its settings: the chips with a
// remove button (a removal asks first and names the archived sessions it
// deletes) and a way to add one: the GitHub picker while GitHub is
// connected, else by name. A pick is sent at once; its
// answer sets the project's repositories. One request at a time.
function RepoEditor({
  project,
  onEvent,
  onDone,
}: {
  project: Project;
  onEvent: (e: Answer) => void;
  onDone: () => void;
}) {
  const { t } = useTranslation("projects");
  const uid = useId();
  const [source, setSource] = useGitHubSource();
  const [sending, setSending] = useState(false);
  // Adds, removals and their questions share one notice slot: the next one
  // takes the old failure down.
  const reposSlot = `project-repos-${project.id}`;
  const failed = (f: RepoFailure) =>
    showFailure(reposSlot, typeof f === "string" ? t(f) : f);
  // removing: the id of the repository whose removal is asked about.
  const [removing, setRemoving] = useState<string | null>(null);
  // listFailed: the picker's list failed (not a lost connection); adding by
  // name is offered beside it.
  const [listFailed, setListFailed] = useState(false);
  const chosen: ChosenRepo[] = project.repos.map((r) => ({
    fullName: r.fullName,
    locked: false,
  }));
  const asked = project.repos.find((r) => r.id === removing);
  const connected = source.kind === "connected";

  const add = (r: ChosenRepo) => {
    if (sending) return;
    clear(reposSlot);
    setSending(true);
    setRemoving(null);
    const was = project.repos;
    const wasKind = project.kind;
    addProjectRepo(project.id, { fullName: r.fullName }).then(
      (p) => {
        setSending(false);
        onEvent({
          kind: "project.updated",
          project: p,
          projectId: p.id,
          set: ["repos", "kind"],
          was: { repos: was, kind: wasKind },
        });
      },
      (err: unknown) => {
        setSending(false);
        const f = repoFailure(err);
        failed(f);
        // The server found no connection after all: adding by name it is.
        if (f === "notFoundPublic" && connected) {
          setListFailed(false);
          setSource({ kind: "offer", expired: true });
        }
      },
    );
  };
  // A removal deletes the archived sessions that used the repository, and
  // archiving a session changes no project on the stream: the count is read
  // again when the question opens, and the removal waits for it. asking
  // counts the questions; an answer to an older one is dropped.
  const asking = useRef(0);
  const [fresh, setFresh] = useState<
    | { state: "loading" }
    | { state: "read"; archived: number }
    | { state: "failed" }
  >({ state: "loading" });
  const ask = (fullName: string) => {
    if (sending) return;
    const r = project.repos.find(
      (x) => repoKey(x.fullName) === repoKey(fullName),
    );
    if (!r) return;
    clear(reposSlot);
    const n = ++asking.current;
    setRemoving(r.id);
    setFresh({ state: "loading" });
    const was = project.repos;
    getProject(project.id).then(
      (p) => {
        if (n !== asking.current) return;
        const now = p.repos.find((x) => x.id === r.id);
        setFresh({ state: "read", archived: now?.archivedSessions ?? 0 });
        onEvent({
          kind: "project.updated",
          project: p,
          projectId: p.id,
          set: ["repos"],
          was: { repos: was },
        });
      },
      (err: unknown) => {
        if (n !== asking.current) return;
        setFresh({ state: "failed" });
        failed(repoFailure(err));
      },
    );
  };
  const cancel = () => {
    asking.current++;
    setRemoving(null);
  };
  const remove = (repo: ProjectRepo) => {
    asking.current++;
    clear(reposSlot);
    setSending(true);
    setRemoving(null);
    const was = project.repos;
    removeProjectRepo(project.id, repo.id).then(
      () => {
        setSending(false);
        onEvent({
          kind: "project.updated",
          project: { ...project, repos: was.filter((x) => x.id !== repo.id) },
          projectId: project.id,
          set: ["repos"],
          was: { repos: was },
        });
      },
      (err: unknown) => {
        setSending(false);
        failed(repoFailure(err));
      },
    );
  };

  const archived = fresh.state === "read" ? fresh.archived : 0;
  const labelId = `${uid}-label`;
  return (
    <div
      className="pset-repos"
      role="group"
      aria-label={t("reposIn", { name: project.name })}
    >
      {/* Not disabled while a request runs: that would take the focus out of
          the search it was picked in. busy drops the picks instead. */}
      <fieldset className="pset-repos-ed" aria-busy={sending}>
        <span className="sr" id={labelId}>
          {t("reposIn", { name: project.name })}
        </span>
        {connected ? (
          <RepoPicker
            chosen={chosen}
            onAdd={add}
            onRemove={ask}
            onDisconnected={() => {
              setListFailed(false);
              setSource({ kind: "offer", expired: true });
            }}
            onFailed={setListFailed}
            busy={sending}
            labelId={labelId}
          />
        ) : (
          <RepoChips chosen={chosen} onRemove={ask} />
        )}
        {(connected ? listFailed : source.kind !== "loading") && (
          <RepoByName
            chosen={chosen}
            onAdd={add}
            busy={sending}
            label={connected ? t("byNameOr") : t("byName")}
          />
        )}
      </fieldset>
      {asked && (
        <div className="confirm" role="alertdialog" aria-label={asked.fullName}>
          {t("repoRemoveConfirm", {
            repo: asked.fullName,
            project: project.name,
          })}
          {archived > 0 && (
            <>
              {" "}
              {t("repoRemoveArchived", {
                count: archived,
                n: formatNumber(archived),
              })}
            </>
          )}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              disabled={sending || fresh.state !== "read"}
              onClick={() => remove(asked)}
            >
              {t("repoRemoveAction")}
            </button>
            <button type="button" className="btn sm ghost" onClick={cancel}>
              {t("cancel")}
            </button>
          </div>
        </div>
      )}
      <div className="row-inline pset-repos-foot">
        <button
          type="button"
          className="btn"
          disabled={sending}
          onClick={onDone}
        >
          {t("reposDone")}
        </button>
      </div>
    </div>
  );
}

type RenameFailure = "invalidName" | "nameTaken";

// RenameForm asks for a project's new name: Enter or Save sends it, Escape or
// Cancel leaves the name as it is. An unchanged name sends nothing. onDone
// gets the renamed project and the name and kind it had when the rename was
// sent, or nothing when the owner leaves.
function RenameForm({
  project,
  onDone,
}: {
  project: Project;
  onDone: (p?: Project, was?: Pick<Project, "name" | "kind">) => void;
}) {
  const { t } = useTranslation("projects");
  const [name, setName] = useState(project.name);
  const [sending, setSending] = useState(false);
  // A refused name, shown at the field; any other failure goes to the
  // notices.
  const [failed, setFailed] = useState<RenameFailure | null>(null);
  const submit = (e: FormEvent) => {
    e.preventDefault();
    const next = name.trim();
    if (next === project.name) {
      onDone();
      return;
    }
    if (next === "") {
      setFailed("invalidName");
      return;
    }
    const slot = `project-rename-${project.id}`;
    clear(slot);
    setSending(true);
    setFailed(null);
    const was = { name: project.name, kind: project.kind };
    updateProject(project.id, { name: next }).then(
      (p) => onDone(p, was),
      (err: unknown) => {
        setSending(false);
        if (err instanceof ApiError && err.field === "name") {
          setFailed(err.code === "conflict" ? "nameTaken" : "invalidName");
        } else {
          showFailure(slot, { code: errorCode(err) });
        }
      },
    );
  };
  return (
    <form
      aria-label={t("renameLabel", { name: project.name })}
      onSubmit={submit}
    >
      <div className="row-inline">
        <input
          className="input sm"
          type="text"
          autoComplete="off"
          autoFocus
          maxLength={64}
          aria-label={t("renameLabel", { name: project.name })}
          aria-invalid={failed !== null || undefined}
          value={name}
          disabled={sending}
          onChange={(e) => setName(e.target.value)}
          onKeyDown={(e) => {
            if (e.key === "Escape") {
              e.preventDefault();
              onDone();
            }
          }}
        />
        <button type="submit" className="btn sm primary" disabled={sending}>
          {sending ? t("saving") : t("save")}
        </button>
        <button
          type="button"
          className="btn sm ghost"
          disabled={sending}
          onClick={() => onDone()}
        >
          {t("cancel")}
        </button>
      </div>
      {failed && (
        <p className="prow-err" role="alert">
          {t(failed)}
        </p>
      )}
    </form>
  );
}
