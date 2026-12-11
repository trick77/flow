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

import { answerLost, createIdea, createSession, errorCode } from "../api";
import type {
  AgentCatalog,
  ClaudeAuth,
  Effort,
  ErrorCode,
  PermissionMode,
  Project,
  Session,
} from "../api/types.gen";
import { clear, show, useOwnedSlots } from "../notify";
import {
  AgentPill,
  ORCHESTRATED_OPENCODE,
  useAgentName,
  useCompositionName,
} from "../shell/AgentPill";
import { ProjectBadge } from "../shell/ProjectBadge";
import { MenuButton } from "../shell/drawer";
import { Icon } from "../shell/Icon";
import type { Echo } from "../shell/SessionView";
import { UserMessage } from "../timeline/Cards";
import {
  choiceKey,
  compositionModels,
  defaultAuth,
  defaultChoice,
  defaultEffort,
  defaultMode,
  defaultProject,
  effortListKey,
  efforts,
  findModel,
  hasOwnEfforts,
  parseChoiceKey,
  refreshCatalog,
  toggledMode,
  useCatalog,
} from "./catalog";
import { DropOverlay, useAttachDrop, useAttachPicker } from "./attachInput";
import { AttachmentStrip } from "./AttachmentStrip";
import { useAttachments, type Draft } from "./attachments";
import "./composer.css";
import { ComposerActions } from "./ComposerActions";
import { ideaText, isIdeaDraft } from "./idea";
import { IdeaList, useIdeas } from "./IdeaList";
import { IdeaSaved, IdeaTag } from "./IdeaNote";
import { useSlashMenu } from "./SlashMenu";
import { authKeys, effortKeys, modeHintKey, modeKeys } from "./modes";
import { Picker, type PickerOption } from "./Picker";
import { useStartProfile } from "./identity";
import { loadPrefs, modelEffortKey, savePrefs } from "./prefs";
import { RepoChoice } from "./RepoChoice";
import { useShiftTabMode } from "./useShiftTabMode";

// The form's notice slots: a new start or another set of images takes the
// old failure down.
const START_SLOT = "new-session-start";
const ATTACH_SLOT = "new-session-attach";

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
  hidden = false,
  profileRev = 0,
  onCreated,
  onAnswerLost,
  onOpenSettings,
  onOpenProjects,
  onNewScratch,
  onBusy,
}: {
  projects: readonly Project[];
  // The project list has answered; projectsError is its failure.
  projectsLoaded?: boolean;
  projectsError?: ErrorCode | null;
  // The project of the session on screen, the default project.
  currentProjectId?: string;
  // The project the sidebar's launcher or a "+" asked for; a new seq is a
  // new ask.
  pick?: { projectId: string; seq: number };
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
  // Makes an empty project and picks it.
  onNewScratch?: () => Promise<void>;
  // Hears when a start begins to run and when it ends, or the form goes; a
  // stable function.
  onBusy?: (busy: boolean) => void;
}) {
  const { t } = useTranslation("composer");
  const agentName = useAgentName();
  const compositionName = useCompositionName();
  const [catalogState, retry] = useCatalog(true);
  const profile = useStartProfile(hidden, profileRev);
  const noIdentity = profile.identityMissing;
  const [prefs] = useState(() => loadPrefs());
  const [projectId, setProjectId] = useState<string | undefined>(
    pick?.projectId,
  );
  // The sidebar's launcher or a project's "+" (pick) switches the draft to
  // that project; not while a start runs.
  const [pickSeen, setPickSeen] = useState(pick?.seq);
  // Repositories left out, per project: a project switched to starts with
  // all of its repositories.
  const [left, setLeft] = useState<Record<string, string[]>>({});
  // The picked model, as choiceKey(provider, model id).
  const [model, setModel] = useState<string>();
  const [mode, setMode] = useState<PermissionMode>();
  // The effort picked by hand and the list it was picked on (effortListKey).
  const [pickedEffort, setPickedEffort] = useState<{
    list: string;
    effort: Effort;
  }>();
  const [auth, setAuth] = useState<ClaudeAuth>();
  const [text, setText] = useState("");
  const [busy, setBusy] = useState(false);
  useEffect(() => {
    if (!busy || !onBusy) return;
    onBusy(true);
    return () => onBusy(false);
  }, [busy, onBusy]);
  // The scratch project is being made.
  const [scratching, setScratching] = useState(false);
  // The first message while the server makes the session: shown as the
  // session will show it, however long a cold sandbox takes.
  const [pending, setPending] = useState<Echo | null>(null);
  // checking: the answer was lost and the session list is being reloaded.
  const [checking, setChecking] = useState(false);
  const [lost, setLost] = useState(false);
  const draftId = useRef<string | null>(null);
  // Images go with the first message, uploaded once the session exists.
  const attach = useAttachments();
  // A rejected image is told once, in a notice; the same one again is told
  // again.
  const attachError = attach.error;
  const dismissAttachError = attach.dismissError;
  useEffect(() => {
    if (attachError === null) return;
    show(ATTACH_SLOT, {
      title: t("actionFailed", { ns: "notify" }),
      body: t(attachError),
      icon: "alert",
      error: true,
    });
    dismissAttachError();
  }, [attachError, dismissAttachError, t]);
  // Another set of images is another draft, and takes an old rejection
  // down.
  const addFiles = (files: File[]) => {
    if (busy || files.length === 0) return;
    clear(ATTACH_SLOT);
    draftId.current = null;
    void attach.add(files);
  };
  const removeFile = (id: string) => {
    draftId.current = null;
    clear(ATTACH_SLOT);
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
      setLost(false);
      setPicks((n) => n + 1);
    }
  }
  const textarea = useRef<HTMLTextAreaElement>(null);
  useEffect(() => {
    if (picks > 0) textarea.current?.focus({ preventScroll: true });
  }, [picks]);
  // The form's failures go with it.
  useOwnedSlots(START_SLOT, ATTACH_SLOT);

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
  // The project's ideas, listed under the box; read again each time the view
  // shows.
  const ideas = useIdeas(project?.id, !hidden);
  // An idea is being kept; the one kept last, told under the box until the
  // text changes, with the project it went to.
  const [keeping, setKeeping] = useState(false);
  const [savedIdea, setSavedIdea] = useState<{
    project: string;
    createdAt: string;
  } | null>(null);
  // Another project is another draft: the old start's and images' failures
  // go.
  const shownProject = project?.id;
  const lastProject = useRef(shownProject);
  useEffect(() => {
    if (lastProject.current === shownProject) return;
    lastProject.current = shownProject;
    clear(START_SLOT);
    clear(ATTACH_SLOT);
  }, [shownProject]);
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
  const offeredEfforts = composition
    ? []
    : efforts(choice?.provider, choice?.model);
  // A hand pick counts only on the list it was made on: the same level means
  // something else on another.
  const effortList = choice && effortListKey(choice.provider, choice.model);
  const effort =
    pickedEffort?.list === effortList ? pickedEffort?.effort : undefined;
  const chosenEffort = composition
    ? undefined
    : effort && offeredEfforts.includes(effort)
      ? effort
      : choice
        ? defaultEffort(choice.provider, prefs, choice.model)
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
    !busy &&
    !checking &&
    !attach.busy;

  // A text that begins with "/idea" (idea.ts) is kept as an idea of the
  // project and starts no session; it needs no agent, model or mode.
  const idea = isIdeaDraft(text);
  const keepIdea = () => {
    const kept = ideaText(text);
    if (kept === null || !project || busy || keeping) return;
    clear(START_SLOT);
    setLost(false);
    setSavedIdea(null);
    setKeeping(true);
    const name = project.name;
    createIdea(project.id, kept)
      .then((saved) => {
        ideas.add(saved);
        draftId.current = null;
        setText("");
        setSavedIdea({ project: name, createdAt: saved.createdAt });
      })
      .catch((err: unknown) =>
        show(START_SLOT, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        }),
      )
      .finally(() => setKeeping(false));
  };
  // An idea of the list goes into the box as the task to start; a text
  // already typed stays above it.
  const takeIdea = (taken: string) => {
    if (!project || busy || keeping) return;
    draftId.current = null;
    setLost(false);
    setSavedIdea(null);
    if (projectId === undefined) setProjectId(project.id);
    setText((typed) =>
      typed.trim() === "" ? taken : `${typed.trimEnd()}\n\n${taken}`,
    );
    textarea.current?.focus({ preventScroll: true });
  };

  const start = () => {
    if (idea) {
      keepIdea();
      return;
    }
    const body = text.trim();
    if (!ready || !project || !choice || !sentMode || body === "") return;
    setSavedIdea(null);
    clear(START_SLOT);
    setBusy(true);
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
    // Sent, as in a session: the message leaves the field for the timeline.
    // A failure puts the text back as typed; draftId stays, so a retry is
    // the same start.
    const typed = text;
    setText("");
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
        // The effort to remember, if any. A model without efforts
        // (chosenEffort is undefined exactly then) leaves the stored ones as
        // they are: the next session on a model that has efforts still
        // starts on its own. So does a start on a stored default without an
        // effort picked by hand: the effort shown followed that default, not
        // the owner's own choice.
        const newEffort = rememberModel || effort ? chosenEffort : undefined;
        const ownEfforts = hasOwnEfforts(choice.model);
        savePrefs({
          projectId: project.id,
          ...(rememberModel
            ? { provider: choice.provider.provider, model: choice.model.id }
            : { provider: stored.provider, model: stored.model }),
          effort: (ownEfforts ? undefined : newEffort) ?? stored.effort,
          modelEfforts:
            ownEfforts && newEffort
              ? {
                  ...stored.modelEfforts,
                  [modelEffortKey(choice.provider.provider, choice.model.id)]:
                    newEffort,
                }
              : stored.modelEfforts,
        });
        onCreated(session, echo, draft);
      },
      (err: unknown) => {
        show(START_SLOT, {
          title: t("actionFailed", { ns: "notify" }),
          body: t(errorCode(err), { ns: "errors" }),
          icon: "alert",
          error: true,
        });
        setBusy(false);
        setPending(null);
        setText(typed);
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
  // Plan and auto back and forth, as in a session's composer; a composition
  // always starts in plan. Nothing to switch to: false.
  const toggleMode = () => {
    const next =
      !composition && sentMode ? toggledMode(sentMode, modes) : undefined;
    if (!next) return false;
    if (!busy) setMode(next);
    return true;
  };
  useShiftTabMode(textarea, toggleMode);

  const edit = (value: string) => {
    draftId.current = null;
    setLost(false);
    setSavedIdea(null);
    // A draft keeps its project: opening a session of another project
    // meanwhile must not move it there.
    if (projectId === undefined && project) setProjectId(project.id);
    setText(value);
  };
  // Flow's own commands, offered while the box holds a lone "/token"; none
  // while a start or an idea holds the box.
  const slash = useSlashMenu(text, edit, busy || keeping);

  const onKeyDown = (e: KeyboardEvent<HTMLTextAreaElement>) => {
    if (slash.onKeyDown(e)) return;
    if (e.key === "Enter" && !e.shiftKey && !e.nativeEvent.isComposing) {
      e.preventDefault();
      start();
      return;
    }
    if (
      e.key === "Tab" &&
      e.shiftKey &&
      !e.nativeEvent.isComposing &&
      !e.ctrlKey &&
      !e.altKey &&
      !e.metaKey
    ) {
      if (toggleMode()) e.preventDefault();
    }
  };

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
        label: compositionName(c.id),
        description: c.available
          ? compositionModels(catalog, c).join(", ")
          : // With Claude there, only OpenCode's key can be missing.
            p.available && c.id === ORCHESTRATED_OPENCODE
            ? t("agentNoKey")
            : unavailable,
        disabled: !p.available || !c.available,
        group,
      })),
    ];
  });
  const modeOptions: PickerOption<PermissionMode>[] = modes.map((m) => {
    // No model picked yet: the default hints. A picked agent: what it
    // declares, none for auto and plan while that is unknown.
    const hint = choice
      ? modeHintKey(m, choice.provider.capabilities)
      : modeKeys[m].hint;
    return {
      value: m,
      label: t(modeKeys[m].label),
      description: hint && t(hint),
      warn: m === "full_access",
    };
  });
  const effortOptions: PickerOption<Effort>[] = offeredEfforts.map((e) => ({
    value: e,
    label: t(effortKeys[e]),
    description: e === "default" ? t("effortDefaultHint") : undefined,
  }));
  const modelName = choice
    ? t("modelOf", {
        agent: agentName(choice.provider.provider),
        model: composition
          ? compositionName(composition.id)
          : choice.model.label,
      })
    : "";
  const authOptions: PickerOption<ClaudeAuth>[] = auths
    .filter((a) => a in authKeys)
    .map((a) => ({ value: a, label: t(authKeys[a]) }));

  let dock: ReactNode;
  // The project's ideas go with the box: no box, no list.
  let ideaList: ReactNode = null;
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
        {onNewScratch && (
          <button
            type="button"
            className="btn sm"
            disabled={scratching}
            onClick={() => {
              setScratching(true);
              void onNewScratch().finally(() => setScratching(false));
            }}
          >
            {t("newScratch")}
          </button>
        )}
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
    ideaList = (
      <IdeaList
        project={project.name}
        ideas={ideas}
        disabled={busy || keeping}
        onUse={takeIdea}
      />
    );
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
          className={idea ? "composer idea" : "composer"}
          onSubmit={onSubmit}
          aria-label={t("newTitle")}
          {...drop.dropHandlers}
        >
          <label className="sr" htmlFor={inputId}>
            {t("startPlaceholder")}
          </label>
          <textarea
            ref={textarea}
            id={inputId}
            rows={2}
            // A sent start empties the field but keeps it read-only: no
            // prompt to type into it until the start fails or the view moves.
            placeholder={pending ? undefined : t("startPlaceholder")}
            value={text}
            readOnly={busy || keeping}
            aria-busy={busy || keeping}
            autoFocus
            onChange={(e) => edit(e.target.value)}
            onKeyDown={onKeyDown}
            onPaste={drop.onPaste}
            {...slash.inputProps}
          />
          {slash.menu}
          {/* While pending the images ride with the echo; a failure
              brings them back here. */}
          {attach.items.length > 0 && !pending && (
            <AttachmentStrip
              items={attach.items}
              disabled={busy}
              onRemove={removeFile}
            />
          )}
          {drop.dragging && <DropOverlay />}
          <div className="comp-bar">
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
            {idea && <IdeaTag project={project.name} />}
            <span className="grow" />
            <button
              className="send labeled"
              type="submit"
              disabled={
                idea
                  ? busy || keeping || ideaText(text) === null
                  : !ready || text.trim() === ""
              }
            >
              <span className="send-t">
                {idea
                  ? t("ideaSave")
                  : busy
                    ? t("starting")
                    : t("startIn", { project: project.name })}
              </span>
              <Icon name="arrowUp" />
            </button>
          </div>
        </form>
        <div className="comp-under" {...drop.dropHandlers}>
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
                      note: hasOwnEfforts(choice.model)
                        ? undefined
                        : t("effortLowered"),
                      value: chosenEffort,
                      options: effortOptions,
                      onChange: (e) =>
                        setPickedEffort({
                          list: effortListKey(choice.provider, choice.model),
                          effort: e as Effort,
                        }),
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
                  composition={composition.id}
                />
                <span>{compositionName(composition.id)}</span>
              </>
            ) : (
              <>
                <AgentPill provider={choice.provider.provider} />
                <span className="pick-label" title={choice.model.label}>
                  <span className="long pick-agent">
                    {agentName(choice.provider.provider)}
                  </span>
                  <span className="pick-model">{choice.model.label}</span>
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
        </div>
        {lost && (
          <p className="comp-note" role="status">
            {checking ? t("startLostChecking") : t("startLost")}
          </p>
        )}
        {savedIdea && !pending && (
          <IdeaSaved
            project={savedIdea.project}
            createdAt={savedIdea.createdAt}
          />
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
              <span className="proj crumb-proj">
                <ProjectBadge project={project} />
                <span>{project.name}</span>
              </span>
              <span className="sep" aria-hidden="true">
                {t("crumbSeparator", { ns: "shell" })}
              </span>
            </>
          )}
          <h2 className="ttl">{t("newTitle")}</h2>
        </div>
      </header>
      <div className="center-body">
        {/* One tree in both states, only classes and slots change: the
            composer keeps its caret, scroll and open menu as the first
            message docks it, and again when a refusal undocks it. Before
            the first message the question and the composer form one group
            in the upper middle. */}
        <div className={pending ? "timeline" : "new-start"}>
          {pending ? null : (
            <div className="new-start__spacer" aria-hidden="true" />
          )}
          {pending ? (
            // Laid out as the session's timeline: the switch to it once the
            // server answers moves nothing.
            <div className="tl">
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
            </div>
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
                <p>{t(repoIds.length > 0 ? "startHint" : "startHintNoRepo")}</p>
                <RepoChoice
                  repos={project.repos}
                  picked={repoIds}
                  disabled={busy}
                  onToggle={toggleRepo}
                  onChange={setRepos}
                />
              </div>
            )
          )}
          <div className={pending ? "dock" : "new-start__dock"}>
            <div className={pending ? "dock-in" : "new-start__comp"}>
              {dock}
            </div>
          </div>
          {!pending && ideaList}
        </div>
      </div>
    </section>
  );
}
