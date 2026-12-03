import {
  useEffect,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  deleteProject,
  errorCode,
  sandboxAction,
  sandboxBusy,
  sandboxStale,
  sandboxStartable,
  type SandboxAction,
  updateProject,
} from "../api";
import type {
  ErrorCode,
  Project,
  ProjectColor,
  Sandbox,
  SandboxState,
} from "../api/types.gen";
import { formatDate, formatDateTime, formatNumber } from "../i18n/format";
import { BADGE_COLORS, badgeColor, Icon, projectBadge } from "../shell";
import type { Answer } from "../sidebar/useSessions";
import { AddProject } from "./AddProject";
import { DefaultModelSelect } from "./DefaultModelField";
import { Page } from "./Page";
import { SetupLog } from "./SetupLog";

// ProjectsPage lists the projects with their sandboxes and creates, renames,
// starts, stops, rebuilds and deletes them. The list is the app's (kept by the app
// event stream). A creation's, a deletion's and a change's answer go to
// onEvent at once, a change's naming the fields it set; a sandbox's state comes
// from the stream alone (an answer may be older than an event the stream has
// shown already).
export function ProjectsPage({
  projects,
  openSessions = {},
  loaded,
  error,
  onEvent,
  nav,
  onBack,
}: {
  projects: Project[];
  // openSessions counts the sessions not archived per project id.
  openSessions?: Record<string, number>;
  loaded: boolean;
  error: ErrorCode | null;
  onEvent: (e: Answer) => void;
  nav: ReactNode;
  onBack?: () => void;
}) {
  const { t } = useTranslation("projects");
  const [adding, setAdding] = useState(false);
  return (
    <Page
      title={t("title")}
      lead={t("lead")}
      nav={nav}
      onBack={onBack}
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
        <div className="pgrid">
          {projects.map((p) => (
            <ProjectCard
              key={p.id}
              project={p}
              open={openSessions[p.id] ?? 0}
              onEvent={onEvent}
            />
          ))}
        </div>
      )}
    </Page>
  );
}

const stateKey: Record<
  SandboxState,
  | "sandboxNone"
  | "sandboxSetup"
  | "sandboxWarm"
  | "sandboxStopping"
  | "sandboxStopped"
  | "sandboxFailed"
  | "sandboxDeleting"
> = {
  none: "sandboxNone",
  setup: "sandboxSetup",
  warm: "sandboxWarm",
  stopping: "sandboxStopping",
  stopped: "sandboxStopped",
  failed: "sandboxFailed",
  deleting: "sandboxDeleting",
};

type Label = {
  key:
    | (typeof stateKey)[SandboxState]
    | "busySetup"
    | "busyStopping"
    | "busyDeleting"
    | "busyWorking"
    | "staleSetup"
    | "staleStop";
  tone: string;
};

// stateLabel is the card's state line: what runs now while the server is
// busy with the sandbox; a setup or stop left behind in words of its own.
function stateLabel(sb: Sandbox): Label {
  if (sandboxBusy(sb)) {
    const key =
      sb.state === "stopping"
        ? "busyStopping"
        : sb.state === "deleting"
          ? "busyDeleting"
          : sb.state === "warm"
            ? "busyWorking"
            : "busySetup";
    return { key, tone: "busy" };
  }
  if (sandboxStale(sb)) {
    return {
      key: sb.state === "setup" ? "staleSetup" : "staleStop",
      tone: "failed",
    };
  }
  return { key: stateKey[sb.state], tone: sb.state };
}

type Pending = "rebuild" | "delete" | null;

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

// ProjectCard is one project: its repositories, its sandbox's state and what
// can be done with it now. Rebuild and delete ask first. The name is renamed
// in place, the default model and the badge colour picked in the facts,
// while the sandbox is busy too (none touches it).
function ProjectCard({
  project,
  open,
  onEvent,
}: {
  project: Project;
  open: number;
  onEvent: (e: Answer) => void;
}) {
  const { t } = useTranslation("projects");
  // sending: this card's own request is under way.
  const [sending, setSending] = useState(false);
  const [confirm, setConfirm] = useState<Pending>(null);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const sb = project.sandbox;
  const state = sb.state;
  // While the server runs an operation on the sandbox, start, stop, rebuild
  // and delete would wait or be refused with sandbox_busy: none is offered.
  const busy = sandboxBusy(sb);
  // A confirmation open when the sandbox turns busy is dropped, not kept for
  // when it ends (the owner asked about a sandbox that has changed since).
  const [wasBusy, setWasBusy] = useState(busy);
  if (busy !== wasBusy) {
    setWasBusy(busy);
    if (busy) setConfirm(null);
  }
  // A failed setup script: its log says why.
  const setupFailed = sb.errorCode === "sandbox_setup_failed";
  const [showLog, setShowLog] = useState(false);
  const [renaming, setRenaming] = useState(false);
  // A rename form open when the delete starts goes (the server refuses it).
  if (renaming && state === "deleting") setRenaming(false);
  // A setup or stopping state left behind (nothing runs) is offered start,
  // rebuild and delete. Stop never: the sandbox is not known to run. A
  // project left in deleting (its rows failed to go) offers the delete again.
  const startable = sandboxStartable(sb);
  const label = stateLabel(sb);

  const run = (call: () => Promise<void>) => {
    setSending(true);
    setFailed(null);
    setConfirm(null);
    call().then(
      () => setSending(false),
      (err: unknown) => {
        setFailed(errorCode(err));
        setSending(false);
      },
    );
  };
  const act = (action: SandboxAction) =>
    run(() => sandboxAction(project.id, action).then(() => undefined));
  const remove = () =>
    run(() =>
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
  // value again and says why, in a line of its own.
  const [wantedModel, setWantedModel] = useState<string | null>(null);
  const [modelFailed, setModelFailed] = useState<ErrorCode | null>(null);
  const wanted = useRef<string | null>(null);
  const inFlight = useRef(false);
  // stored is the default the list holds now, read when a request is sent.
  const stored = useRef(project.defaultModel);
  useEffect(() => {
    stored.current = project.defaultModel;
  }, [project.defaultModel]);
  const sendModel = (v: string) => {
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
        setModelFailed(errorCode(err));
      },
    );
  };
  const chooseModel = (v: string) => {
    setModelFailed(null);
    wanted.current = v;
    setWantedModel(v);
    if (!inFlight.current) sendModel(v);
  };

  // The badge colour saves on choice, as the default model does: the choice
  // shows at once (swatch and badge), arrow keys step from it, one request
  // at a time and the latest choice sent after it, never the same value
  // twice in a row. A refused request with a newer choice waiting sends that
  // one; with none, the stored colour shows again and the line the default
  // model uses says why.
  const storedColorOf = (p: Project): ProjectColor => p.color ?? "auto";
  const [wantedColor, setWantedColor] = useState<ProjectColor | null>(null);
  const wantedC = useRef<ProjectColor | null>(null);
  const colorInFlight = useRef(false);
  const storedColor = useRef(storedColorOf(project));
  useEffect(() => {
    storedColor.current = project.color ?? "auto";
  }, [project.color]);
  const sendColor = (c: ProjectColor) => {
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
        setModelFailed(errorCode(err));
      },
    );
  };
  const chooseColor = (c: ProjectColor) => {
    if (c === (wantedC.current ?? storedColor.current)) return;
    setModelFailed(null);
    wantedC.current = c;
    setWantedColor(c);
    if (!colorInFlight.current) sendColor(c);
  };
  const shownColor = wantedColor ?? storedColorOf(project);

  const badge = projectBadge(project.name);
  const color = badgeColor({ ...project, color: shownColor });
  return (
    <article className="pcard" aria-label={project.name}>
      <div className="pcard-h">
        <span
          className={color ? `pbadge bc-${color}` : "pbadge"}
          aria-hidden="true"
        >
          {badge}
        </span>
        <div className="nm">
          <h2 className="name">{project.name}</h2>
          <div className="repo">
            {t("repoCount", {
              count: project.repos.length,
              n: formatNumber(project.repos.length),
            })}
          </div>
        </div>
        {!renaming && state !== "deleting" && (
          <button
            type="button"
            className="btn sm ghost"
            aria-label={t("rename", { name: project.name })}
            title={t("rename", { name: project.name })}
            onClick={() => setRenaming(true)}
          >
            <Icon name="edit" />
          </button>
        )}
        <span className={`sbx ${label.tone}`} role="status">
          {t(label.key)}
        </span>
      </div>
      {renaming && (
        <RenameForm
          project={project}
          onDone={(p, was) => {
            if (p)
              onEvent({
                kind: "project.updated",
                project: p,
                projectId: p.id,
                set: ["name"],
                was: was === undefined ? undefined : { name: was },
              });
            setRenaming(false);
          }}
        />
      )}
      <ul className="prepos" aria-label={t("reposIn", { name: project.name })}>
        {project.repos.map((r) => (
          <li key={r.id} className="chip">
            <Icon name="repo" />
            <span className="mono">{r.fullName}</span>
          </li>
        ))}
      </ul>
      <dl>
        <dt>{t("created")}</dt>
        <dd>{formatDate(new Date(project.createdAt))}</dd>
        <dt>{t("lastUsed")}</dt>
        <dd>
          {sb.lastUsedAt ? formatDateTime(new Date(sb.lastUsedAt)) : t("never")}
        </dd>
        {sb.flowdVersion && (
          <>
            <dt>{t("flowd")}</dt>
            <dd className="mono" title={sb.flowdVersion}>
              {sb.flowdVersion}
            </dd>
          </>
        )}
        {state !== "deleting" && (
          <>
            <dt>{t("defaultModel")}</dt>
            <dd className="pcard-model">
              <DefaultModelSelect
                aria-label={t("defaultModelLabel", { name: project.name })}
                noneLabel={t("defaultModelNone")}
                value={wantedModel ?? project.defaultModel}
                onChange={chooseModel}
              />
            </dd>
            <dt>{t("colorLabel")}</dt>
            <dd className="pcard-color">
              <ColorPicker
                project={project}
                value={shownColor}
                onChange={chooseColor}
              />
            </dd>
          </>
        )}
      </dl>
      {modelFailed && (
        <p className="pcard-err" role="alert">
          {t(modelFailed, { ns: "errors" })}
        </p>
      )}
      {sb.errorCode && state === "failed" && (
        <p className="pcard-err">{t(sb.errorCode, { ns: "errors" })}</p>
      )}
      {setupFailed && showLog && <SetupLog projectId={project.id} />}
      {failed && (
        <p className="pcard-err" role="alert">
          {failed === "project_has_sessions" && open > 0
            ? t("openSessions", { count: open, n: formatNumber(open) })
            : t(failed, { ns: "errors" })}
        </p>
      )}
      {busy && <p className="pcard-busy">{t("busyNote")}</p>}
      {confirm && !busy && (
        <div className="confirm" role="alertdialog" aria-label={project.name}>
          {confirm === "rebuild"
            ? t("confirmRebuild", { name: project.name })
            : t("confirmDelete", { name: project.name })}
          <div className="row-inline">
            <button
              type="button"
              className="btn sm danger"
              onClick={confirm === "rebuild" ? () => act("rebuild") : remove}
            >
              {confirm === "rebuild"
                ? t("confirmRebuildAction")
                : t("confirmDeleteAction")}
            </button>
            <button
              type="button"
              className="btn sm ghost"
              onClick={() => setConfirm(null)}
            >
              {t("cancel")}
            </button>
          </div>
        </div>
      )}
      {!confirm && !busy && (
        <div className="pcard-foot">
          {startable && (
            <button
              type="button"
              className="btn sm"
              disabled={sending}
              onClick={() => act("start")}
            >
              {t("start")}
            </button>
          )}
          {state === "warm" && (
            <button
              type="button"
              className="btn sm"
              disabled={sending}
              onClick={() => act("stop")}
            >
              {t("stop")}
            </button>
          )}
          {setupFailed && (
            <button
              type="button"
              className="btn sm ghost"
              aria-expanded={showLog}
              onClick={() => setShowLog((s) => !s)}
            >
              <Icon name="list" />
              {showLog ? t("hideSetupLog") : t("setupLog")}
            </button>
          )}
          {state !== "deleting" && (
            <button
              type="button"
              className="btn sm ghost"
              disabled={sending}
              onClick={() => setConfirm("rebuild")}
            >
              <Icon name="reload" />
              {t("rebuild")}
            </button>
          )}
          <button
            type="button"
            className="btn sm ghost"
            disabled={sending}
            onClick={() => setConfirm("delete")}
          >
            <Icon name="trash" />
            {t("delete")}
          </button>
        </div>
      )}
    </article>
  );
}

type RenameFailure = "invalidName" | "nameTaken" | { code: ErrorCode };

// RenameForm asks for a project's new name: Enter or Save sends it, Escape or
// Cancel leaves the name as it is. An unchanged name sends nothing. onDone
// gets the renamed project and the name it had when the rename was sent, or
// nothing when the owner leaves.
function RenameForm({
  project,
  onDone,
}: {
  project: Project;
  onDone: (p?: Project, was?: string) => void;
}) {
  const { t } = useTranslation("projects");
  const [name, setName] = useState(project.name);
  const [sending, setSending] = useState(false);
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
    setSending(true);
    setFailed(null);
    const was = project.name;
    updateProject(project.id, { name: next }).then(
      (p) => onDone(p, was),
      (err: unknown) => {
        setSending(false);
        if (err instanceof ApiError && err.field === "name") {
          setFailed(err.code === "conflict" ? "nameTaken" : "invalidName");
        } else {
          setFailed({ code: errorCode(err) });
        }
      },
    );
  };
  return (
    <form
      className="pcard-rename"
      aria-label={t("renameLabel", { name: project.name })}
      onSubmit={submit}
    >
      <div className="row-inline">
        <input
          className="input"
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
        <p className="pcard-err" role="alert">
          {typeof failed === "string"
            ? t(failed)
            : t(failed.code, { ns: "errors" })}
        </p>
      )}
    </form>
  );
}
