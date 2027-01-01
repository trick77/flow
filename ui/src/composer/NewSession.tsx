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
  ErrorCode,
  PermissionMode,
  Project,
  Session,
  SessionKind,
  SessionSummary,
} from "../api/types.gen";
import { ChatButton } from "../chat";
import { clear, showFailure, useOwnedSlots } from "../notify";
import { useAgentName, useCompositionName } from "../shell/agents";
import { ProjectBadge } from "../shell/ProjectBadge";
import { shownStatus } from "../sidebar/status";
import { MenuButton } from "../shell/drawer";
import { repoName } from "../shell/repos";
import { Icon } from "../shell/Icon";
import { isComposingKey } from "../shell/composingKey";
import type { Echo } from "../shell/SessionView";
import type { SettingsTab } from "../shell/route";
import { UserMessage } from "../timeline/Cards";
import {
  type Choice,
  choiceKey,
  defaultAuth,
  defaultChoice,
  defaultMode,
  defaultProject,
  findModel,
  parseChoiceKey,
  refreshCatalog,
  specCapable,
  useCatalog,
} from "./catalog";
import { KindSwitch } from "./KindSwitch";
import { DropOverlay, useAttachDrop, useAttachPicker } from "./attachInput";
import { AttachmentStrip } from "./AttachmentStrip";
import { useAttachments, type Draft } from "./attachments";
import { useSendIdea } from "./Composer";
import "./composer.css";
import { ComposerActions } from "./ComposerActions";
import { ideaText, isIdeaDraft } from "./idea";
import { IdeaList, useIdeas } from "./IdeaList";
import { IdeaSaved, IdeaTag } from "./IdeaNote";
import { useSlashMenu } from "./SlashMenu";
import { authKeys, modeKeys } from "./modes";
import { Picker } from "./Picker";
import { buildDefault, specDefault, useFableLimit } from "./fableLimit";
import { useStartProfile } from "./identity";
import { useSessionOptions } from "./sessionOptions";
import { loadPrefs, savePrefs } from "./prefs";
import { RepoChoice } from "./RepoChoice";
import { useSandboxBusy } from "./sandboxLoad";
import { SpecChip, SpecShelf } from "./SpecShelf";
import { useComposerBox, useComposerFocus } from "./useComposerFocus";
import { useShiftTabToggle } from "./useShiftTabToggle";
import { WhoDoes } from "./WhoDoes";
import type { BuildWay } from "../course/BuildChoice";
import { readySpecs, specFrozen, specVersion } from "../shell/specs";

// SpecPick is a spec session New session is asked to start from: a build
// (as: the way picked on its Build step), or a revision of a built spec
// (as revise); a new seq is a new ask.
export interface SpecPick {
  id: string;
  seq: number;
  as?: BuildWay | "revise";
}

// firstComposition is the first available composition of an available
// provider: an orchestrated build's default when none is stored.
function firstComposition(catalog: AgentCatalog): Choice | undefined {
  for (const p of catalog.providers) {
    const c = p.available && p.compositions?.find((x) => x.available);
    if (c) return findModel(catalog, c.id, p.provider);
  }
  return undefined;
}

// The form's notice slots: a new start or another set of images takes the
// old failure down.
const START_SLOT = "new-session-start";
const ATTACH_SLOT = "new-session-attach";

// NewSession starts a session: the project, its repositories (of several
// the owner picks first, RepoChoice), the model, the permission mode and the first message. The models
// and modes come from the agent catalog; without an agent that can run it
// points to Settings instead. The project of the session on screen is the
// default, else the one used last in this browser. The model a start begins
// with is the project's stored default, else the owner's, else the catalog's,
// never the last one used; a stored composition counts as
// one while it is available; a spec begins on Fable or Opus instead
// (specDefault). A model picked by hand stays across a project
// switch. A session runs on its model's default effort. Every session starts
// in plan mode (defaultMode), never in the one picked last. A new form
// begins as Spec (a spec session is asked for each time, a revision is one);
// the switch moves it to Build, and a spec pick fixes the kind. A spec
// session runs on a model that can write a spec, in plan. A build may start from a ready spec of the
// project (the shelf under the box, or specPick): its plan goes in front of
// the first message, so the start defaults to auto, and on the spec's own
// model, Opus for Fable's (buildDefault), unless picked otherwise; a pick for an orchestrated build begins on a composition.
// Orchestrating starts only from one: without it the compositions are listed
// disabled and a composition picked gives way to the default model, the pick
// kept for when a spec comes back. A revision (specPick as revise) is a spec session on the built
// spec's project, its kind fixed; the server puts the spec it revises in
// front of the owner's text. onCreated gets the session the moment the
// server has made it.
//
// The app keeps it mounted while another view shows (hidden): the draft and
// a start under way survive a look elsewhere.
export function NewSession({
  projects,
  projectsLoaded = true,
  projectsError = null,
  currentProjectId,
  pick,
  sessions = [],
  specPick,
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
  // new ask. repoIds: the repositories picked there with it.
  pick?: { projectId: string; repoIds?: string[]; seq: number };
  // The app's session list: the project's ready specs come from it.
  sessions?: readonly SessionSummary[];
  // The spec session a link asked to build from (/new?spec=<id>) or the
  // Build step picked: Build, on its project, with it in the box; or a
  // built spec to revise.
  specPick?: SpecPick;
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
  // Opens Settings, on the tab given (its topic: the connections for a
  // missing agent); without one on the tab shown last.
  onOpenSettings: (tab?: SettingsTab) => void;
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
  const options = useSessionOptions();
  const [catalogState, retry] = useCatalog(true);
  const profile = useStartProfile(hidden, profileRev);
  const fable = useFableLimit(hidden);
  const noIdentity = profile.identityMissing;
  const [prefs] = useState(() => loadPrefs());
  const [projectId, setProjectId] = useState<string | undefined>(
    pick?.projectId,
  );
  // The sidebar's launcher or a project's "+" (pick) switches the draft to
  // that project; not while a start runs.
  const [pickSeen, setPickSeen] = useState(pick?.seq);
  // The repositories picked, per project or spec started from.
  const [repoPicks, setRepoPicks] = useState<
    Record<string, string[] | undefined>
  >(pick?.repoIds ? { [pick.projectId]: pick.repoIds } : {});
  // The project or spec a start was tried in without a repository picked.
  const [askedRepo, setAskedRepo] = useState<string>();
  // The picked model, as choiceKey(provider, model id).
  const [model, setModel] = useState<string>();
  // The kind shown is derived (below): a resolved spec pick fixes it, else
  // the owner's pick here, else the latched default. A pick writes this
  // choice too: taken out again, its kind stays.
  const [chosen, setChosen] = useState<SessionKind | undefined>(
    specPick ? (specPick.as === "revise" ? "spec" : "build") : undefined,
  );
  const [mode, setMode] = useState<PermissionMode>();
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
    showFailure(ATTACH_SLOT, t(attachError));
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
  const [textarea, boxRef, boxed] = useComposerBox();
  const drop = useAttachDrop(textarea, !busy, addFiles);
  const attachPicker = useAttachPicker(addFiles);
  // The setup last sent with draftId: the server knows a start by its client
  // id alone, so another setup (model, spec, repositories, ...) needs another
  // id, or a retry after a lost answer opens the session of the old one.
  const draftSetup = useRef<string | null>(null);
  const inputId = useId();
  // A "+" while a start runs is dropped, not held: applied after a refusal
  // it would clear that refusal and move the draft away from it; after a
  // success the next new session begins on its own default anyway.
  // Counts the picks applied: each puts the focus in the textarea.
  const [picks, setPicks] = useState(0);
  // The spec the build starts from, as picked: it counts while it is a ready
  // spec of the project shown (fromSpec below).
  const revising = specPick?.as === "revise";
  const [specId, setSpecId] = useState<string | undefined>(
    revising ? undefined : specPick?.id,
  );
  // The way the Build step picked: its default model.
  const [way, setWay] = useState<BuildWay | undefined>(
    specPick?.as === "revise" ? undefined : specPick?.as,
  );
  // The built spec a revision is started for.
  const [revises, setRevises] = useState<string | undefined>(
    revising ? specPick?.id : undefined,
  );
  const [specPickSeen, setSpecPickSeen] = useState(specPick?.seq);
  if (pick && pick.seq !== pickSeen) {
    setPickSeen(pick.seq);
    if (!busy) {
      setProjectId(pick.projectId);
      // Without repositories too: a project asked for alone asks again, an
      // earlier pick there would be started with unseen.
      const { projectId: to, repoIds } = pick;
      setRepoPicks((p) => ({ ...p, [to]: repoIds }));
      setSpecId(undefined);
      setWay(undefined);
      setRevises(undefined);
      setLost(false);
      setPicks((n) => n + 1);
    }
  }
  // A link to build from a spec: Build, on the spec's project; a revise: a
  // spec session there. Not yet listed (the list still loading), the
  // project follows the spec once it is (project below). The way's model
  // stands in for one picked before.
  if (specPick && specPick.seq !== specPickSeen) {
    setSpecPickSeen(specPick.seq);
    if (!busy) {
      const as = specPick.as;
      const revise = as === "revise";
      setSpecId(revise ? undefined : specPick.id);
      setRevises(revise ? specPick.id : undefined);
      setWay(as === "revise" ? undefined : as);
      setChosen(revise ? "spec" : "build");
      setModel(undefined);
      setProjectId(sessions.find((s) => s.id === specPick.id)?.projectId);
      setLost(false);
      setPicks((n) => n + 1);
    }
  }
  useEffect(() => {
    if (picks > 0) textarea.current?.focus({ preventScroll: true });
  }, [picks, textarea]);
  // Each time it shows, too. The box comes only with a project and the
  // catalog: the focus waits for it.
  useComposerFocus(textarea, hidden || !boxed ? undefined : "shown");
  // The form's failures go with it.
  useOwnedSlots(START_SLOT, ATTACH_SLOT);

  // Each time it shows again, the catalog is asked again: a credential may
  // have been added in Settings meanwhile (the mount asks by itself).
  const shown = useRef(!hidden);
  useEffect(() => {
    if (!hidden && !shown.current) refreshCatalog();
    shown.current = !hidden;
  }, [hidden]);

  const pickedId = revises ?? specId;
  const specProject =
    pickedId === undefined
      ? undefined
      : sessions.find((s) => s.id === pickedId)?.projectId;
  const project =
    projects.find((p) => p.id === projectId) ??
    projects.find((p) => p.id === specProject) ??
    defaultProject(projects, prefs, currentProjectId);
  const catalog: AgentCatalog | undefined =
    catalogState.state === "ready" ? catalogState.catalog : undefined;
  const storedDefaults = {
    project: project?.defaultModel,
    owner: profile.defaultModel,
  };
  // A spec session runs on a spec-capable model alone (below): the one the
  // defaults would begin on. None: nothing here can write a spec.
  const specModel = catalog
    ? defaultChoice(catalog, storedDefaults, specCapable)
    : undefined;
  // The default kind, latched when the catalog first answers for this
  // form: a catalog read again (a credential changed) must not flip a form
  // under the owner's hands. The switch jumps at most once, Spec to Build.
  // A new form (a start mounts one anew) latches anew.
  const [defaultKind, setDefaultKind] = useState<SessionKind | undefined>(
    undefined,
  );
  if (catalog && defaultKind === undefined) {
    setDefaultKind(specModel ? "spec" : "build");
  }
  const specs = readySpecs(sessions, project?.id);
  // A pick resolved against the list: the ready spec a build starts from,
  // or the built spec a revision is for. Unresolved (not listed yet, gone,
  // already built otherwise) it fixes nothing: the kind follows the choice
  // the pick wrote and the switch shows.
  const builtPick = specs.find((s) => s.id === specId);
  const revisedPick = sessions.find(
    (s) => s.id === revises && s.projectId === project?.id && specFrozen(s),
  );
  // The kind shown, derived: a resolved spec pick fixes it (a revision is a
  // spec session, a build from a spec a build one), else the owner's pick
  // in the switch, else the latched default (Spec until the catalog
  // answers).
  const kind: SessionKind = revisedPick
    ? "spec"
    : builtPick
      ? "build"
      : (chosen ?? defaultKind ?? "spec");
  const spec = kind === "spec";
  // A build's checks run slower on a busy sandbox: said before the start, in
  // no one's way. A spec runs none.
  const sandboxBusy = useSandboxBusy(!hidden && !spec);
  const working = sessions.filter((s) =>
    ["working", "queued"].includes(shownStatus(s)),
  ).length;
  // The spec a build starts from: none for a spec session.
  const fromSpec = spec ? undefined : builtPick;
  // The built spec a revision is for: a spec session of the project shown.
  const revised = spec ? revisedPick : undefined;
  // A build from a spec starts without text: the plan is the task. Not with
  // images, which go in a later message that needs text.
  const bareStart = !!fromSpec && attach.items.length === 0;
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
  const picked = model ? parseChoiceKey(model) : undefined;
  const byHand = catalog
    ? findModel(catalog, picked?.model, picked?.provider)
    : undefined;
  // Orchestrating starts from a ready spec (the server answers
  // spec_required): without one a composition is no choice for a build.
  const buildable = (c: Choice) => !!fromSpec || !c.composition;
  const buildPick = byHand && buildable(byHand) ? byHand : undefined;
  // A spec's own model, for a build from it or a revision of it.
  const startsFrom = fromSpec ?? revised;
  const ownModel =
    catalog && startsFrom
      ? findModel(catalog, startsFrom.model, startsFrom.provider)
      : undefined;
  const wayChoice =
    catalog && fromSpec
      ? way === "orchestrated"
        ? (defaultChoice(catalog, storedDefaults, (c) => !!c.composition) ??
          firstComposition(catalog))
        : ownModel && buildDefault(ownModel)
      : undefined;
  // Reviewed was asked for and no composition can run: the start waits for a
  // pick by hand, never builds without review unasked.
  const noComposition =
    !!catalog &&
    !!fromSpec &&
    way === "orchestrated" &&
    !buildPick &&
    !wayChoice;
  const buildChoice = catalog
    ? (buildPick ??
      wayChoice ??
      defaultChoice(catalog, storedDefaults, buildable))
    : undefined;
  // A spec session runs on a spec-capable model alone: the pick, else Fable
  // or Opus by Fable's limit (specDefault, over the stored defaults, which are
  // a build's), else (a revision) the spec's own, else the first of the usual
  // defaults that qualifies. The pick stays as it is, so Build gets it back (a
  // composition included).
  const specChoice = catalog
    ? byHand && specCapable(byHand)
      ? byHand
      : (specDefault(catalog, fable.full, auth) ??
        (ownModel && revised && specCapable(ownModel) ? ownModel : specModel))
    : undefined;
  const choice = spec ? specChoice : buildChoice;
  const modes = (catalog?.modes ?? []).filter((m) => m in modeKeys);
  const chosenMode =
    mode ?? (catalog ? defaultMode({ ...catalog, modes }) : undefined);
  const composition = choice?.composition;
  // A spec session plans, whatever was picked for a build; a build from a
  // spec has its plan already and runs in auto, orchestrated or not. The
  // server holds both there anyway.
  const sentMode: PermissionMode | undefined = spec
    ? "plan"
    : fromSpec
      ? "auto"
      : chosenMode;
  const auths = choice?.provider.claudeAuths ?? [];
  const chosenAuth =
    choice?.provider.provider === "claude"
      ? auth && auths.includes(auth)
        ? auth
        : defaultAuth(choice.provider)
      : undefined;
  // The repositories of the start; undefined: the owner has not chosen yet,
  // and nothing starts. A project with one has nothing to choose. A build
  // from a spec and a revision begin on the spec session's (named without
  // their owner there, in lower case): on others a build cannot go on from it.
  const repoKey = startsFrom?.id ?? project?.id ?? "";
  const repoPick = ((): string[] | undefined => {
    const ids = (project?.repos ?? []).map((r) => r.id);
    if (ids.length < 2) return ids;
    const theirs = (project?.repos ?? [])
      .filter((r) =>
        startsFrom?.repos.includes(repoName(r.fullName).toLowerCase()),
      )
      .map((r) => r.id);
    // Taken back by the owner (undefined under its key), the spec's do not
    // return by themselves.
    if (!(repoKey in repoPicks)) return theirs.length > 0 ? theirs : undefined;
    const own = repoPicks[repoKey];
    if (!own) return undefined;
    const kept = ids.filter((id) => own.includes(id));
    // Picked ones that left the project meanwhile are no "no repository".
    return own.length > 0 && kept.length === 0 ? undefined : kept;
  })();
  const pickRepos = (ids: string[] | undefined) => {
    // The draft keeps its project from here on, as with a text (edit).
    if (projectId === undefined && project) setProjectId(project.id);
    setRepoPicks((p) => ({ ...p, [repoKey]: ids }));
    setAskedRepo(undefined);
  };
  const repoAsked = repoPick === undefined && askedRepo === repoKey;
  // What the question and the send button name: the one repository picked of
  // several, else the project.
  const onlyRepo =
    project && project.repos.length > 1 && repoPick?.length === 1
      ? project.repos.find((r) => r.id === repoPick[0])
      : undefined;
  const startPlace = onlyRepo
    ? repoName(onlyRepo.fullName)
    : (project?.name ?? "");

  // A start waits for this showing's profile read: before it answers, the
  // model shown may be the catalog's default rather than the owner's,
  // and the session would run on the wrong model. A spec waits for Fable's
  // limit likewise.
  const ready =
    profile.settled &&
    (!spec || fable.settled) &&
    !!project &&
    !!choice &&
    !noComposition &&
    !!sentMode &&
    !busy &&
    !checking &&
    !attach.busy;

  // A text that begins with "/idea" (idea.ts) is kept as an idea of the
  // project and starts no session; it needs no agent, model or mode.
  const idea = isIdeaDraft(text);
  const sendIdea = useSendIdea();
  const keepIdea = () => {
    const kept = ideaText(text);
    if (kept === null || !project || busy || keeping) return;
    clear(START_SLOT);
    setLost(false);
    setSavedIdea(null);
    setKeeping(true);
    const name = project.name;
    sendIdea(project.id, kept)
      .then((saved) => {
        ideas.add(saved);
        draftId.current = null;
        setText("");
        setSavedIdea({ project: name, createdAt: saved.createdAt });
      })
      .catch((err: unknown) =>
        showFailure(START_SLOT, { code: errorCode(err) }),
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
    if (!ready || !project || !choice || !sentMode) return;
    if (body === "" && !bareStart) return;
    if (!repoPick) {
      setAskedRepo(repoKey);
      return;
    }
    setSavedIdea(null);
    clear(START_SLOT);
    setBusy(true);
    setLost(false);
    // One client id per draft, kept across retries: the server makes one
    // session per message.clientId, so a retry after a lost answer does not
    // start a second one. A new text or another setup is a new draft.
    const items = attach.items;
    const setup = {
      projectId: project.id,
      repoIds: repoPick,
      provider: choice.provider.provider,
      claudeAuth: chosenAuth,
      model: choice.model.id,
      mode: sentMode,
      ...(spec ? { kind: "spec" as const } : {}),
      ...(fromSpec ? { specId: fromSpec.id } : {}),
      ...(revised ? { revises: revised.id } : {}),
      // With images the server makes the session but holds the message: it
      // takes no images, the app uploads them and sends the message under
      // the same client id.
      ...(items.length > 0 ? { holdMessage: true } : {}),
    };
    const sent = JSON.stringify(setup);
    if (draftSetup.current !== sent) draftId.current = null;
    draftSetup.current = sent;
    const clientId = (draftId.current ??= crypto.randomUUID());
    const draft: Draft | undefined =
      items.length > 0
        ? {
            clientId,
            text: body,
            items: items.map(({ id, name, mediaType, blob }) => ({
              id,
              name,
              mediaType,
              blob,
            })),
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
      // Its card at once; the plan comes with the logged message. A
      // revision's is the spec it revises (the server attaches the one the
      // build works by now: the same, or a later revision).
      ...(startsFrom
        ? {
            spec: {
              sessionId: startsFrom.id,
              title: startsFrom.title,
              plan: "",
              ...(specVersion(startsFrom) !== undefined
                ? { version: specVersion(startsFrom) }
                : {}),
              ...(revised ? { revision: "base" as const } : {}),
            },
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
    createSession({ ...setup, message: { clientId, text: body } }).then(
      (session) => {
        savePrefs({ projectId: project.id });
        onCreated(session, echo, draft);
      },
      (err: unknown) => {
        showFailure(START_SLOT, { code: errorCode(err) });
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
  // Shift+Tab switches spec and build here: the first choice of a new
  // session. The mode keeps the key in a session's composer; here it has
  // its picker. While a start holds the form nothing switches and the key
  // does what it always does.
  // Another kind is another session: a start whose answer was lost must not
  // be found again under its id, in the old kind.
  const changeKind = (next: SessionKind) => {
    if (next === kind) return;
    draftId.current = null;
    setLost(false);
    setChosen(next);
  };
  // A revision is a spec session, a build from a spec a build: the kind is
  // fixed while the chip stands.
  const kindFixed = !!revised || !!fromSpec;
  const toggleKind = () => {
    if (busy || kindFixed) return false;
    changeKind(spec ? "build" : "spec");
    return true;
  };
  useShiftTabToggle(textarea, toggleKind);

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
    if (e.key === "Enter" && !e.shiftKey && !isComposingKey(e)) {
      e.preventDefault();
      // Held: the Enter that opened this view (the box takes the focus
      // then) must not start the draft standing in it.
      if (!e.repeat) start();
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
      // Held after a switch: neither flip again nor move the focus.
      if (e.repeat) {
        if (!busy && !kindFixed) e.preventDefault();
      } else if (toggleKind()) e.preventDefault();
    }
  };

  const modelOptions = spec
    ? options.models(catalog, { compositions: false, spec: true })
    : options.models(catalog, {
        compositions: true,
        compositionsOff: !fromSpec,
      });
  const anyComposition = (catalog?.providers ?? []).some(
    (p) => (p.compositions ?? []).length > 0,
  );
  const modelNote = spec
    ? t("specModels")
    : !fromSpec && anyComposition
      ? t("compositionsNeedSpec")
      : undefined;
  // Picking a spec, or taking it out: the box takes the focus back.
  const pickSpec = (id: string | undefined) => {
    if (busy) return;
    if (id !== undefined && projectId === undefined && project) {
      setProjectId(project.id);
    }
    setSpecId(id);
    // A pick writes Build into the choice; taken out again, the form stays
    // on it (as a specPick's write does).
    if (id !== undefined) setChosen("build");
    // The Build step's way was for the spec it came with.
    setWay(undefined);
    setLost(false);
    textarea.current?.focus({ preventScroll: true });
  };
  const modeOptions = options.modes(modes, choice?.provider);
  const modelName = choice
    ? t("modelOf", {
        model: composition
          ? compositionName(composition.id)
          : choice.model.label,
        agent: agentName(choice.provider.provider),
      })
    : "";
  const authOptions = options.auths(auths);

  let dock: ReactNode;
  // The project's ideas and ready specs go with the box: no box, no list.
  let ideaList: ReactNode = null;
  let specShelf: ReactNode = null;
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
  } else if (!buildChoice) {
    dock = (
      <div className="start-notice" role="alert">
        <p>{t("noAgent")}</p>
        <button
          type="button"
          className="btn sm"
          onClick={() => onOpenSettings("connections")}
        >
          {t("openSettings")}
        </button>
      </div>
    );
  } else {
    // A revision and a build from a spec have their task: the spec's plan.
    ideaList = !revised && !fromSpec && (
      <IdeaList
        project={project.name}
        ideas={ideas}
        disabled={busy || keeping}
        spec={spec}
        onUse={takeIdea}
      />
    );
    specShelf = !spec && (
      <SpecShelf
        specs={specs}
        picked={fromSpec?.id}
        disabled={busy}
        onPick={pickSpec}
      />
    );
    const placeholder = t(
      revised
        ? "revisePlaceholder"
        : spec
          ? "specPlaceholder"
          : bareStart
            ? "fromSpecPlaceholder"
            : fromSpec
              ? "fromSpecImagesPlaceholder"
              : "startPlaceholder",
    );
    dock = (
      <>
        {/* Docked with the first message, the kind is decided; a
            revision's and a build from a spec's are fixed. */}
        {!pending && !kindFixed && (
          <KindSwitch
            kind={kind}
            disabled={busy}
            hidden={hidden}
            onChange={changeKind}
          />
        )}
        {noIdentity && (
          <div className="start-notice quiet" role="status">
            <p>{t("noIdentity")}</p>
            <button
              type="button"
              className="btn sm"
              onClick={() => onOpenSettings("general")}
            >
              {t("openProfile")}
            </button>
          </div>
        )}
        {sandboxBusy && !idea && !pending && (
          <p className="load-hint" role="status">
            {working > 0
              ? t("sandboxBusyWorking", { count: working })
              : t("sandboxBusy")}
          </p>
        )}
        <form
          className={idea ? "composer idea" : "composer"}
          onSubmit={onSubmit}
          aria-label={t("newTitle")}
        >
          {startsFrom && !pending && (
            <SpecChip
              spec={startsFrom}
              revise={!!revised}
              disabled={busy}
              onRemove={() =>
                revised ? setRevises(undefined) : pickSpec(undefined)
              }
            />
          )}
          <label className="sr" htmlFor={inputId}>
            {placeholder}
          </label>
          <textarea
            ref={boxRef}
            id={inputId}
            rows={2}
            // A sent start empties the field but keeps it read-only: no
            // prompt to type into it until the start fails or the view moves.
            placeholder={pending ? undefined : placeholder}
            value={text}
            readOnly={busy || keeping}
            aria-busy={busy || keeping}
            // Where the key switches the kind: in the box, not on the tabs.
            aria-keyshortcuts={busy || kindFixed ? undefined : "Shift+Tab"}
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
                  : !ready || (text.trim() === "" && !bareStart)
              }
            >
              <span className="send-t">
                {idea
                  ? t("ideaSave")
                  : busy
                    ? t("starting")
                    : t(revised ? "reviseIn" : spec ? "specIn" : "startIn", {
                        project: startPlace,
                      })}
              </span>
              <Icon name="arrowUp" />
            </button>
          </div>
        </form>
        {/* No model can write a spec: nothing to pick, the reason instead. */}
        {!choice ? (
          <p className="comp-note spec-none" role="status">
            {t("specNoModel")}
          </p>
        ) : (
          <div className="comp-under">
            <Picker
              label={modelName}
              note={modelNote}
              value={choiceKey(choice.provider.provider, choice.model.id)}
              options={modelOptions}
              onChange={setModel}
            >
              {composition ? (
                <span>{compositionName(composition.id)}</span>
              ) : (
                <span className="pick-label" title={choice.model.label}>
                  <span className="pick-model">{choice.model.label}</span>
                  <span className="long pick-agent">
                    {agentName(choice.provider.provider)}
                  </span>
                </span>
              )}
            </Picker>
            {spec ? (
              // Fixed for a spec session, not a choice: a chip in the mode
              // picker's place.
              <span
                className="picker picker-ro spec-chip"
                title={t("specToolsTitle")}
              >
                <Icon name="lock" />
                <span className="spec-chip-t">{t("specTools")}</span>
              </span>
            ) : (
              sentMode &&
              (fromSpec ? (
                // A build from a spec runs in auto: not a choice.
                <span
                  className="picker picker-ro"
                  role="img"
                  aria-label={t("modeOf", {
                    mode: t(modeKeys[sentMode].label),
                  })}
                  title={t("modeFromSpec")}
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
              ))
            )}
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
        )}
        {noComposition ? (
          <p className="comp-note who-does" role="status">
            {t("compositionNone")}
          </p>
        ) : (
          catalog && choice && <WhoDoes catalog={catalog} choice={choice} />
        )}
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
        <span className="hdr-spacer" />
        <div className="hdr-icons">
          <ChatButton hidden={hidden} />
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
                    i18nKey={
                      revised
                        ? "reviseQuestion"
                        : spec
                          ? "specQuestion"
                          : "startQuestion"
                    }
                    values={{
                      project: startPlace,
                      title: revised?.title ?? "",
                    }}
                    components={{
                      name: <span className="empty-start__name" />,
                    }}
                  />
                </p>
                <p>
                  {t(
                    !repoPick
                      ? "startHintPickRepo"
                      : repoPick.length === 0
                        ? "startHintNoRepo"
                        : fromSpec &&
                            !composition &&
                            choice?.provider.provider === "claude"
                          ? "startHintFromSpec"
                          : onlyRepo
                            ? "startHintOneRepo"
                            : "startHint",
                  )}
                </p>
                <RepoChoice
                  key={repoKey}
                  repos={project.repos}
                  picked={repoPick}
                  asked={repoAsked}
                  disabled={busy}
                  onChange={pickRepos}
                  onClicked={() =>
                    textarea.current?.focus({ preventScroll: true })
                  }
                />
              </div>
            )
          )}
          <div className={pending ? "dock" : "new-start__dock"}>
            <div className={pending ? "dock-in" : "new-start__comp"}>
              {dock}
            </div>
          </div>
          {!pending && specShelf}
          {!pending && ideaList}
        </div>
      </div>
    </section>
  );
}
