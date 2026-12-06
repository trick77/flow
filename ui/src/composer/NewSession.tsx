import {
  useEffect,
  useId,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
  type ReactNode,
} from "react";
import { Trans, useTranslation } from "react-i18next";

import { answerLost, createSession, errorCode } from "../api";
import type {
  AgentCatalog,
  ClaudeAuth,
  Effort,
  ErrorCode,
  PermissionMode,
  Project,
  Session,
} from "../api/types.gen";
import { AgentPill, useAgentName } from "../shell/AgentPill";
import { ProjectBadge } from "../shell/ProjectBadge";
import { MenuButton } from "../shell/drawer";
import { Icon } from "../shell/Icon";
import type { Echo } from "../shell/SessionView";
import { byLastUse } from "../sidebar/group";
import { UserMessage } from "../timeline/Cards";
import {
  choiceKey,
  compositionModels,
  defaultAuth,
  defaultChoice,
  defaultEffort,
  defaultMode,
  defaultProject,
  efforts,
  findModel,
  parseChoiceKey,
  refreshCatalog,
  useCatalog,
} from "./catalog";
import { DropOverlay, useAttachDrop, useAttachPicker } from "./attachInput";
import { AttachmentStrip } from "./AttachmentStrip";
import { useAttachments, type Draft } from "./attachments";
import "./composer.css";
import { ComposerActions } from "./ComposerActions";
import { authKeys, effortKeys, modeHintKey, modeKeys } from "./modes";
import { Picker, type PickerOption } from "./Picker";
import { useStartProfile } from "./identity";
import { loadPrefs, savePrefs } from "./prefs";
import { RepoChoice } from "./RepoChoice";

// From this many projects on, the project menu has a search field and lists
// the most recently used first.
export const PROJECT_SEARCH_FROM = 8;

// NewSession starts a session: the project, its repositories (all picked at
// first), the model, the effort, the permission mode and the first message.
// The models, efforts and modes come from the agent catalog; without an agent
// that can run it points to Settings instead. The project of the session on
// screen is the default, else the one used last in this browser. The model a
// start begins with is the project's stored default, else the owner's, else
// the last one used in this browser, else the catalog's; a stored
// composition counts as one while it is available. A model picked by hand
// stays across a project switch. The last effort used is the default next
// time. Every session starts in plan mode (defaultMode), never in the one
// picked last; an orchestrated one cannot leave it at the start. onCreated
// gets the session the moment the server has made it.
//
// The app keeps it mounted while another view shows (hidden): the draft and
// a start under way survive a look elsewhere.
export function NewSession({
  projects,
  projectsLoaded = true,
  projectsError = null,
  currentProjectId,
  pick,
  lastUse,
  nav,
  hidden = false,
  profileRev = 0,
  onCreated,
  onAnswerLost,
  onOpenSettings,
  onOpenProjects,
  onProject,
}: {
  projects: readonly Project[];
  // The project list has answered; projectsError is its failure.
  projectsLoaded?: boolean;
  projectsError?: ErrorCode | null;
  // The project of the session on screen, the default project.
  currentProjectId?: string;
  // The project a project's "+" asked for; a new seq is a new ask.
  pick?: { projectId: string; seq: number };
  // When each project was last worked in (ms): a long project menu lists
  // the most recent first.
  lastUse?: ReadonlyMap<string, number>;
  nav?: ReactNode;
  hidden?: boolean;
  // Counts the app stream's profile.updated frames: the profile (git
  // identity notice, owner's default model) is read again on each.
  profileRev?: number;
  // echo is the first message as sent, for the session to show at once.
  // draft: a first message with images, which the server holds back: the
  // app uploads them and sends it.
  onCreated: (session: Session, echo: Echo, draft?: Draft) => void;
  // A start whose answer was lost may have made the session: the app reloads
  // its session list, so the session shows before a retry is offered.
  onAnswerLost?: () => Promise<void>;
  onOpenSettings: () => void;
  onOpenProjects: () => void;
  // The project the session would start in, on each change; undefined once
  // it unmounts (the sidebar's draft row follows it).
  onProject?: (projectId: string | undefined) => void;
}) {
  const { t } = useTranslation("composer");
  const agentName = useAgentName();
  const orchestratedName = t("agentOrchestrated", { ns: "common" });
  const [catalogState, retry] = useCatalog(true);
  const profile = useStartProfile(hidden, profileRev);
  const noIdentity = profile.identityMissing;
  const [prefs] = useState(() => loadPrefs());
  const [projectId, setProjectId] = useState<string | undefined>(
    pick?.projectId,
  );
  // A project's "+" in the sidebar (pick) switches the draft to that
  // project as a pick in the project menu does; not while a start runs.
  const [pickSeen, setPickSeen] = useState(pick?.seq);
  // Repositories left out, per project: a project switched to starts with
  // all of its repositories.
  const [left, setLeft] = useState<Record<string, string[]>>({});
  // The picked model, as choiceKey(provider, model id).
  const [model, setModel] = useState<string>();
  const [mode, setMode] = useState<PermissionMode>();
  const [effort, setEffort] = useState<Effort>();
  const [auth, setAuth] = useState<ClaudeAuth>();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  // The first message while the server makes the session: shown as the
  // session will show it, however long a cold sandbox takes.
  const [pending, setPending] = useState<Echo | null>(null);
  // checking: the answer was lost and the session list is being reloaded.
  const [checking, setChecking] = useState(false);
  const [error, setError] = useState<ErrorCode | null>(null);
  const [lost, setLost] = useState(false);
  const draftId = useRef<string | null>(null);
  // Images go with the first message, uploaded once the session exists.
  const attach = useAttachments();
  // Another set of images is another draft.
  const addFiles = (files: File[]) => {
    if (busy || files.length === 0) return;
    draftId.current = null;
    void attach.add(files);
  };
  const removeFile = (id: string) => {
    draftId.current = null;
    attach.remove(id);
  };
  const drop = useAttachDrop(!busy, addFiles);
  const attachPicker = useAttachPicker(addFiles);
  // The project draftId was made for: the server knows a start by its
  // client id alone, so another project needs another id.
  const draftProject = useRef<string | null>(null);
  const inputId = useId();
  // A "+" while a start runs is dropped, not held: applied after a refusal
  // it would clear that refusal and move the draft away from it; after a
  // success the next new session begins on its own default anyway.
  // Counts the picks applied: each puts the focus in the textarea.
  const [picks, setPicks] = useState(0);
  if (pick && pick.seq !== pickSeen) {
    setPickSeen(pick.seq);
    if (!busy) {
      setProjectId(pick.projectId);
      setError(null);
      setLost(false);
      setPicks((n) => n + 1);
    }
  }
  const textarea = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (picks > 0) textarea.current?.focus({ preventScroll: true });
  }, [picks]);

  // Each time it shows again, the catalog is asked again: a credential may
  // have been added in Settings meanwhile (the mount asks by itself).
  const shown = useRef(!hidden);
  useEffect(() => {
    if (!hidden && !shown.current) refreshCatalog();
    shown.current = !hidden;
  }, [hidden]);

  const project =
    projects.find((p) => p.id === projectId) ??
    defaultProject(projects, prefs, currentProjectId);
  const targetId = project?.id;
  // The latest onProject, so a new function from the parent is no change.
  const reportProject = useRef(onProject);
  useEffect(() => {
    reportProject.current = onProject;
  });
  useEffect(() => {
    reportProject.current?.(targetId);
  }, [targetId]);
  useEffect(() => () => reportProject.current?.(undefined), []);
  const catalog: AgentCatalog | undefined =
    catalogState.state === "ready" ? catalogState.catalog : undefined;
  const picked = model ? parseChoiceKey(model) : undefined;
  const byHand = catalog
    ? findModel(catalog, picked?.model, picked?.provider)
    : undefined;
  const choice = catalog
    ? (byHand ??
      defaultChoice(catalog, prefs, {
        project: project?.defaultModel,
        owner: profile.defaultModel,
      }))
    : undefined;
  // Only a model picked by hand, or the one the browser would begin on
  // anyway (remembered, else the catalog's), becomes the last one used: a
  // project's or the owner's stored default must not preselect elsewhere.
  const unstored =
    catalog && !byHand ? defaultChoice(catalog, prefs) : undefined;
  const rememberModel =
    !!choice &&
    (!!byHand ||
      (!!unstored &&
        choiceKey(unstored.provider.provider, unstored.model.id) ===
          choiceKey(choice.provider.provider, choice.model.id)));
  const modes = (catalog?.modes ?? []).filter((m) => m in modeKeys);
  const chosenMode =
    mode ?? (catalog ? defaultMode({ ...catalog, modes }) : undefined);
  // A composition brings its own efforts and starts in plan, whatever is
  // sent: no effort picker, and the mode shows as plan.
  const composition = choice?.composition;
  // A mode picked by hand ends where a composition takes over, picked or
  // preselected: shown as Plan meanwhile, it must not come back unseen with
  // the next model. A composition preselected after a pick (the owner's
  // default arriving with the profile read, a project switch) drops it too,
  // so this runs on every render, not only on a model pick.
  if (composition && mode !== undefined) setMode(undefined);
  const offeredEfforts = composition ? [] : efforts(choice?.provider);
  const chosenEffort = composition
    ? undefined
    : effort && offeredEfforts.includes(effort)
      ? effort
      : choice
        ? defaultEffort(choice.provider, prefs)
        : undefined;
  const sentMode: PermissionMode | undefined = composition
    ? "plan"
    : chosenMode;
  const auths = choice?.provider.claudeAuths ?? [];
  const chosenAuth =
    choice?.provider.provider === "claude"
      ? auth && auths.includes(auth)
        ? auth
        : defaultAuth(choice.provider)
      : undefined;
  // A project with one repository has nothing to choose: that one goes in,
  // whatever was left out while it had more.
  const leftOut =
    project && project.repos.length > 1 ? (left[project.id] ?? []) : [];
  const repoIds = project
    ? project.repos.filter((r) => !leftOut.includes(r.id)).map((r) => r.id)
    : [];

  const toggleRepo = (id: string) => {
    if (!project) return;
    setLeft((l) => ({
      ...l,
      [project.id]: leftOut.includes(id)
        ? leftOut.filter((x) => x !== id)
        : [...leftOut, id],
    }));
  };
  const setRepos = (ids: string[]) => {
    if (!project) return;
    setLeft((l) => ({
      ...l,
      [project.id]: project.repos
        .map((r) => r.id)
        .filter((id) => !ids.includes(id)),
    }));
  };

  // A start waits for this showing's profile read: before it answers, the
  // model shown may be the remembered one rather than the owner's default,
  // and the session would run on the wrong model.
  const ready =
    profile.settled &&
    !!project &&
    !!choice &&
    !!sentMode &&
    repoIds.length > 0 &&
    !busy &&
    !checking &&
    !attach.busy;

  const start = () => {
    const body = text.trim();
    if (!ready || !project || !choice || !sentMode || body === "") return;
    setBusy(true);
    setError(null);
    setLost(false);
    // One client id per draft, kept across retries: the server makes one
    // session per message.clientId, so a retry after a lost answer does not
    // start a second one. A new text is a new draft.
    if (draftProject.current !== project.id) draftId.current = null;
    draftProject.current = project.id;
    const clientId = (draftId.current ??= crypto.randomUUID());
    // With images the server makes the session but holds the message: it
    // takes no images, the app uploads them and sends
    // the message under the same client id.
    const items = attach.items;
    const draft: Draft | undefined =
      items.length > 0
        ? {
            clientId,
            text: body,
            items: items.map(({ id, name, blob }) => ({ id, name, blob })),
          }
        : undefined;
    const echo: Echo = {
      messageId: clientId,
      text: body,
      ts: new Date().toISOString(),
      ...(draft
        ? {
            attachments: draft.items.map(({ id, name, blob }) => ({
              id,
              name,
              mediaType: blob.type,
              size: blob.size,
            })),
          }
        : {}),
    };
    setPending(echo);
    // The draft's project stays as started, whatever is opened meanwhile.
    setProjectId(project.id);
    createSession({
      projectId: project.id,
      repoIds,
      provider: choice.provider.provider,
      claudeAuth: chosenAuth,
      model: choice.model.id,
      effort: chosenEffort,
      mode: sentMode,
      message: { clientId, text: body },
      ...(draft ? { holdMessage: true } : {}),
    }).then(
      (session) => {
        const stored = loadPrefs();
        savePrefs({
          projectId: project.id,
          ...(rememberModel
            ? { provider: choice.provider.provider, model: choice.model.id }
            : { provider: stored.provider, model: stored.model }),
          // An agent that takes no effort (chosenEffort is undefined exactly
          // then) leaves the stored one as it is: the next session of an agent
          // that has efforts still starts on it. So does a start on a stored
          // default without an effort picked by hand: the effort shown
          // followed that default's agent, not the owner's own choice.
          effort:
            !rememberModel && !effort
              ? stored.effort
              : (chosenEffort ?? stored.effort),
        });
        onCreated(session, echo, draft);
      },
      (err: unknown) => {
        setError(errorCode(err));
        setBusy(false);
        setPending(null);
        if (!answerLost(err) || !onAnswerLost) return;
        // The session may exist: show it in the list before a retry.
        setLost(true);
        setChecking(true);
        onAnswerLost()
          .catch(() => {})
          .finally(() => setChecking(false));
      },
    );
  };

  const onSubmit = (e: FormEvent) => {
    e.preventDefault();
    start();
  };
  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      start();
    }
  };

  // A long project menu searches and lists the most recently used first, as
  // the sidebar's idle projects; a short one keeps the list's order.
  const longMenu = projects.length >= PROJECT_SEARCH_FROM;
  const byUse = longMenu ? byLastUse(projects, lastUse ?? new Map()) : projects;
  const projectOptions: PickerOption<string>[] = byUse.map((p) => ({
    value: p.id,
    label: p.name,
    lead: <ProjectBadge project={p} />,
  }));
  const modelOptions: PickerOption<string>[] = (
    catalog?.providers ?? []
  ).flatMap((p) => {
    // What such a model lacks follows its agent: Claude a sign-in, OpenCode
    // a stored provider key.
    const unavailable = t(
      p.provider === "claude" ? "agentUnavailable" : "agentNoKey",
    );
    const group = agentName(p.provider);
    return [
      ...p.models.map((m) => ({
        value: choiceKey(p.provider, m.id),
        label: m.label,
        description: p.available ? (m.via ?? undefined) : unavailable,
        disabled: !p.available,
        group,
      })),
      ...(p.compositions ?? []).map((c) => ({
        value: choiceKey(p.provider, c.id),
        label: orchestratedName,
        description: c.available
          ? compositionModels(catalog, c).join(", ")
          : unavailable,
        disabled: !p.available || !c.available,
        group,
      })),
    ];
  });
  const modeOptions: PickerOption<PermissionMode>[] = modes.map((m) => ({
    value: m,
    label: t(modeKeys[m].label),
    description: t(modeHintKey(m, choice?.provider.provider)),
    warn: m === "full_access",
  }));
  const effortOptions: PickerOption<Effort>[] = offeredEfforts.map((e) => ({
    value: e,
    label: t(effortKeys[e]),
    description: e === "default" ? t("effortDefaultHint") : undefined,
  }));
  const modelName = choice
    ? t("modelOf", {
        agent: agentName(choice.provider.provider),
        model: composition ? orchestratedName : choice.model.label,
      })
    : "";
  const authOptions: PickerOption<ClaudeAuth>[] = auths
    .filter((a) => a in authKeys)
    .map((a) => ({ value: a, label: t(authKeys[a]) }));

  // projectPicker is the project menu: the composer's chip while the
  // composer shows, else the header crumb (a failed catalog or no agent
  // must not leave the project fixed).
  const projectPicker = (
    p: Project,
    className: string,
    placement: "up" | "down",
    disabled: boolean,
    chip: boolean,
  ) => (
    <Picker
      label={t("projectOf", { name: p.name })}
      heading={t("project")}
      value={p.id}
      options={projectOptions}
      onChange={(id) => {
        setProjectId(id);
        setError(null);
        setLost(false);
      }}
      className={className}
      placement={placement}
      disabled={disabled}
      search={
        longMenu
          ? {
              label: t("projectSearch"),
              placeholder: t("projectSearchPlaceholder"),
              empty: t("projectSearchNone"),
            }
          : undefined
      }
    >
      <ProjectBadge project={p} />
      <span className={chip ? "t" : undefined}>{p.name}</span>
    </Picker>
  );
  // The composer form shows (its chip picks the project).
  let composing = false;
  let dock: ReactNode;
  if (!project && !projectsLoaded) {
    dock = (
      <p className="start-notice" role="status">
        {t("projectsLoading")}
      </p>
    );
  } else if (!project && projectsError) {
    dock = (
      <div className="start-notice" role="alert">
        <p>
          {t("projectsFailed")} {t(projectsError, { ns: "errors" })}
        </p>
      </div>
    );
  } else if (!project) {
    dock = (
      <div className="start-notice" role="status">
        <p>{t("noProject")}</p>
        <button type="button" className="btn sm" onClick={onOpenProjects}>
          {t("openProjects")}
        </button>
      </div>
    );
  } else if (catalogState.state === "loading") {
    dock = (
      <p className="start-notice" role="status">
        {t("catalogLoading")}
      </p>
    );
  } else if (catalogState.state === "failed") {
    dock = (
      <div className="start-notice" role="alert">
        <p>
          {t("catalogFailed")} {t(catalogState.error, { ns: "errors" })}
        </p>
        <button type="button" className="btn sm" onClick={retry}>
          {t("retry")}
        </button>
      </div>
    );
  } else if (!choice) {
    dock = (
      <div className="start-notice" role="alert">
        <p>{t("noAgent")}</p>
        <button type="button" className="btn sm" onClick={onOpenSettings}>
          {t("openSettings")}
        </button>
      </div>
    );
  } else {
    composing = true;
    dock = (
      <>
        {noIdentity && (
          <div className="start-notice quiet" role="status">
            <p>{t("noIdentity")}</p>
            <button type="button" className="btn sm" onClick={onOpenSettings}>
              {t("openProfile")}
            </button>
          </div>
        )}
        <form
          className="composer"
          onSubmit={onSubmit}
          aria-label={t("newTitle")}
          {...drop.dropHandlers}
        >
          <div className="comp-target">
            {projectPicker(project, "picker target-pick", "up", busy, true)}
          </div>
          <label className="sr" htmlFor={inputId}>
            {t("startPlaceholder")}
          </label>
          <textarea
            ref={textarea}
            id={inputId}
            rows={2}
            placeholder={t("startPlaceholder")}
            value={text}
            readOnly={busy}
            aria-busy={busy}
            autoFocus
            onChange={(e) => {
              draftId.current = null;
              setLost(false);
              // A draft keeps its project: opening a session of another
              // project meanwhile must not move it there.
              if (projectId === undefined) setProjectId(project.id);
              setText(e.target.value);
            }}
            onKeyDown={onKeyDown}
            onPaste={drop.onPaste}
          />
          {attach.items.length > 0 && (
            <AttachmentStrip
              items={attach.items}
              disabled={busy}
              onRemove={removeFile}
            />
          )}
          {drop.dragging && <DropOverlay />}
          <div className="comp-bar">
            <Picker
              label={
                chosenEffort
                  ? t("modelEffortOf", {
                      name: modelName,
                      effort: t(effortKeys[chosenEffort]),
                    })
                  : modelName
              }
              value={choiceKey(choice.provider.provider, choice.model.id)}
              options={modelOptions}
              onChange={setModel}
              sections={
                chosenEffort
                  ? [
                      {
                        key: "effort",
                        heading: t("effort"),
                        note: t("effortLowered"),
                        value: chosenEffort,
                        options: effortOptions,
                        onChange: (e) => setEffort(e as Effort),
                      },
                    ]
                  : undefined
              }
            >
              {composition ? (
                <>
                  <AgentPill
                    provider={choice.provider.provider}
                    role="orchestrator"
                  />
                  <span>{orchestratedName}</span>
                </>
              ) : (
                <>
                  <AgentPill provider={choice.provider.provider} />
                  <span>
                    <span className="long">
                      {t("agentPrefix", {
                        agent: agentName(choice.provider.provider),
                      })}
                    </span>
                    {choice.model.label}
                  </span>
                </>
              )}
              {chosenEffort && chosenEffort !== "default" && (
                <span className="pick-sub">{t(effortKeys[chosenEffort])}</span>
              )}
            </Picker>
            {sentMode &&
              (composition ? (
                // Fixed, not a disabled picker: its reason must be
                // reachable, and an open mode menu closes with it.
                <span
                  className="picker picker-ro"
                  role="img"
                  aria-label={`${t("modeOf", {
                    mode: t(modeKeys[sentMode].label),
                  })}. ${t("orchestratedPlans")}`}
                  title={t("orchestratedPlans")}
                >
                  <Icon name="shield" />
                  <span className="mode-t" aria-hidden="true">
                    {t(modeKeys[sentMode].label)}
                  </span>
                </span>
              ) : (
                <Picker
                  label={t("modeOf", { mode: t(modeKeys[sentMode].label) })}
                  heading={t("mode")}
                  value={sentMode}
                  options={modeOptions}
                  onChange={setMode}
                >
                  <Icon name="shield" />
                  <span className="mode-t">{t(modeKeys[sentMode].label)}</span>
                </Picker>
              ))}
            {authOptions.length > 1 && chosenAuth && (
              <Picker
                label={t("claudeAuthOf", { auth: t(authKeys[chosenAuth]) })}
                heading={t("claudeAuth")}
                value={chosenAuth}
                options={authOptions}
                onChange={setAuth}
              >
                <Icon name="key" />
                <span>{t(authKeys[chosenAuth])}</span>
              </Picker>
            )}
            {attachPicker.input}
            <ComposerActions
              disabled={busy}
              actions={[
                {
                  key: "attach",
                  icon: "image",
                  label: t("attach"),
                  onSelect: attachPicker.open,
                },
              ]}
            />
            <span className="grow" />
            <button
              className="send labeled"
              type="submit"
              disabled={!ready || text.trim() === ""}
            >
              <span className="send-t">
                {busy ? t("starting") : t("startIn", { project: project.name })}
              </span>
              <Icon name="arrowUp" />
            </button>
          </div>
        </form>
        {attach.error && (
          <p className="comp-error" role="alert">
            {t(attach.error)}
          </p>
        )}
        {error && (
          <p className="comp-error" role="alert">
            {t(error, { ns: "errors" })}
            {lost && <> {checking ? t("startLostChecking") : t("startLost")}</>}
          </p>
        )}
      </>
    );
  }

  return (
    <section className="view" aria-label={t("newTitle")} hidden={hidden}>
      <header className="hdr">
        <MenuButton />
        <div className="crumb">
          {project && projects.length > 0 && (
            <>
              {composing ? (
                <span className="proj crumb-proj">
                  <ProjectBadge project={project} />
                  <span>{project.name}</span>
                </span>
              ) : (
                projectPicker(project, "proj crumb-pick", "down", false, false)
              )}
              <span className="sep" aria-hidden="true">
                {t("crumbSeparator", { ns: "shell" })}
              </span>
            </>
          )}
          <h2 className="ttl">{t("newTitle")}</h2>
        </div>
        <span className="hdr-spacer" />
        {nav}
      </header>
      <div className="center-body">
        <div className="timeline">
          <div className="tl">
            {pending ? (
              // Laid out as the session's timeline: the switch to it once
              // the server answers moves nothing.
              <>
                <UserMessage
                  item={{
                    type: "user",
                    key: `echo:${pending.messageId}`,
                    text: pending.text,
                    ts: pending.ts,
                    origin: "user",
                    ...(pending.attachments
                      ? { attachments: pending.attachments }
                      : {}),
                  }}
                />
                <p className="start-pending" role="status" aria-live="polite">
                  {t("startingSession")}
                </p>
              </>
            ) : (
              project && (
                <div className="empty-start">
                  <p className="big">
                    <Trans
                      t={t}
                      i18nKey="startQuestion"
                      values={{ project: project.name }}
                      components={{
                        name: <span className="empty-start__name" />,
                      }}
                    />
                  </p>
                  <p>{t("startHint")}</p>
                  <RepoChoice
                    repos={project.repos}
                    picked={repoIds}
                    disabled={busy}
                    onToggle={toggleRepo}
                    onChange={setRepos}
                  />
                  {repoIds.length === 0 && (
                    <p className="rpick-note" role="alert">
                      {t("reposNone")}
                    </p>
                  )}
                </div>
              )
            )}
          </div>
          <div className="dock">
            <div className="dock-in">{dock}</div>
          </div>
        </div>
      </div>
    </section>
  );
}
