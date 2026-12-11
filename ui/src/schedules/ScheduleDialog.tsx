import {
  useEffect,
  useId,
  useMemo,
  useRef,
  useState,
  type FormEvent,
  type KeyboardEvent,
} from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import {
  ApiError,
  createSchedule,
  errorCode,
  parseSchedule,
  updateSchedule,
} from "../api";
import type {
  AgentCatalog,
  ClaudeAuth,
  Effort,
  ErrorCode,
  PermissionMode,
  Project,
  Provider,
  Schedule,
  SchedulePreview,
  ScheduleUpdate,
} from "../api/types.gen";
import {
  choiceKey,
  defaultAuth,
  defaultEffort,
  efforts,
  findModel,
  parseChoiceKey,
  useCatalog,
  type Choice,
} from "../composer/catalog";
import { authKeys, effortKeys, modeKeys } from "../composer/modes";
import { Picker } from "../composer/Picker";
import { loadPrefs } from "../composer/prefs";
import { useSessionOptions } from "../composer/sessionOptions";
import { formatDateTime, formatNumber } from "../i18n/format";
import { Joined, useSeparator } from "./parts";
import { ProjectPicker } from "./ProjectPicker";
import "./schedules.css";

export const PROMPT_MAX = 4000;
export const NAME_MAX = 80;
// How long the When field rests before its text is read.
export const PARSE_DELAY_MS = 400;

const FOCUSABLE =
  'button:not(:disabled), input:not(:disabled), textarea:not(:disabled), [tabindex]:not([tabindex="-1"])';

// The slot under the When field. kept: an edited schedule's own, while its
// text is as saved. failed: own is the failure's own sentence, when it has
// one (ownSentence); else its code's.
type Slot =
  | { state: "kept" }
  | { state: "empty" }
  | { state: "reading" }
  | { state: "ready"; preview: SchedulePreview }
  | { state: "failed"; code: ErrorCode; own?: "noHelper" | "invalidTimeZone" };

type Field = "name" | "projects" | "model" | "mode" | "prompt" | "interval";

// The dialog's field for a field the server names.
const fieldOf: Record<string, Field> = {
  name: "name",
  projectIds: "projects",
  provider: "model",
  model: "model",
  effort: "model",
  claudeAuth: "model",
  mode: "mode",
  prompt: "prompt",
  interval: "interval",
  template: "interval",
  cron: "interval",
};

const invalidKeys = {
  name: "invalidName",
  projects: "invalidProjects",
  model: "invalidModel",
  mode: "invalidMode",
  prompt: "invalidPrompt",
  interval: "invalidInterval",
} as const satisfies Record<Field, string>;

// ownSentence is the sentence of a failure the owner mends outside the
// dialog: the helper model that reads the text is not configured, or the
// profile's time zone, on whose wall clock the slot is drawn, cannot be
// used. Both are said under the When field, where the slot would show.
function ownSentence(err: unknown): "noHelper" | "invalidTimeZone" | undefined {
  if (!(err instanceof ApiError)) return undefined;
  if (err.code === "provider_unavailable" && err.field === "interval") {
    return "noHelper";
  }
  if (err.code === "invalid_request" && err.field === "timeZone") {
    return "invalidTimeZone";
  }
  return undefined;
}

// firstChoice is the model a new schedule begins on: the one last started
// with in this browser, else the first available agent's default. Never a
// composition: a schedule runs on one model.
function firstChoice(catalog: AgentCatalog): Choice | undefined {
  const prefs = loadPrefs();
  const remembered = findModel(catalog, prefs.model, prefs.provider);
  if (remembered && !remembered.composition) return remembered;
  const provider = catalog.providers.find(
    (p) => p.available && p.models.length > 0,
  );
  if (!provider) return undefined;
  const model =
    provider.models.find((m) => m.id === provider.defaultModel) ??
    provider.models[0];
  return { provider, model };
}

// ScheduleDialog makes a schedule or edits one: its name, projects, model,
// effort, mode, prompt and when it runs. Without a name Flow writes one from
// the prompt. The When text is read by the
// server after a rest (PARSE_DELAY_MS) and the slot it drew is shown;
// Another slot draws again. Save sends the text with that slot, so the
// saved one is the one shown. An edited schedule keeps its slot while the
// text stays and no other was drawn, and sends only what changed. A field
// the server refuses says so under it.
export function ScheduleDialog({
  schedule,
  projects,
  onSaved,
  onClose,
}: {
  // Absent: a new schedule.
  schedule?: Schedule;
  projects: readonly Project[];
  onSaved: (schedule: Schedule) => void;
  onClose: () => void;
}) {
  const { t } = useTranslation("schedules");
  const options = useSessionOptions();
  const titleId = useId();
  const uid = useId();
  const [catalogState, retry] = useCatalog(true);
  const catalog =
    catalogState.state === "ready" ? catalogState.catalog : undefined;

  // A name Flow wrote (the prompt's first line, the helper model's) is not
  // the owner's to keep: the field is empty and says so, and only a typed
  // name is sent. A schedule that does not say who wrote its name shows it.
  // As the dialog opened: the schedule prop follows the event stream, and a
  // rename elsewhere must not turn the emptied field into a cleared name.
  const [flowNamed] = useState(
    () =>
      schedule?.nameSource === "prompt" || schedule?.nameSource === "helper",
  );
  const [name, setName] = useState(flowNamed ? "" : (schedule?.name ?? ""));
  const [projectIds, setProjectIds] = useState<string[]>(
    () =>
      schedule?.projectIds.filter((id) => projects.some((p) => p.id === id)) ??
      [],
  );
  // The dialog offers no scratch project (the API takes one). One the edited
  // schedule runs in is listed while it is selected, so it can be taken out:
  // unchecked it is gone, and Select all cannot bring it back.
  const offered = useMemo(
    () =>
      projects.filter((p) => p.kind !== "scratch" || projectIds.includes(p.id)),
    [projects, projectIds],
  );
  const [picked, setPicked] = useState<
    { provider: Provider; model: string } | undefined
  >(schedule && { provider: schedule.provider, model: schedule.model });
  const [effort, setEffort] = useState<Effort | undefined>(schedule?.effort);
  const [mode, setMode] = useState<PermissionMode | undefined>(schedule?.mode);
  const [auth, setAuth] = useState<ClaudeAuth | undefined>(
    schedule?.claudeAuth,
  );
  const [prompt, setPrompt] = useState(schedule?.prompt ?? "");
  const [interval, setIntervalText] = useState(schedule?.interval ?? "");
  const [slot, setSlot] = useState<Slot>(
    schedule ? { state: "kept" } : { state: "empty" },
  );
  const [saving, setSaving] = useState(false);
  const [refused, setRefused] = useState<Partial<Record<Field, true>>>({});
  const [failed, setFailed] = useState<ErrorCode | null>(null);

  useEffect(() => {
    const before = document.activeElement;
    return () => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);

  // The When text is read once it rests; reads counts them, an answer to an
  // older one is dropped.
  const timer = useRef<ReturnType<typeof setTimeout> | null>(null);
  const reads = useRef(0);
  const rest = () => {
    if (timer.current !== null) clearTimeout(timer.current);
    timer.current = null;
  };
  useEffect(
    () => () => {
      if (timer.current !== null) clearTimeout(timer.current);
      timer.current = null;
    },
    [],
  );
  const read = (text: string) => {
    rest();
    const n = ++reads.current;
    setSlot({ state: "reading" });
    parseSchedule({ interval: text }).then(
      (preview) => {
        if (n === reads.current) setSlot({ state: "ready", preview });
      },
      (err: unknown) => {
        if (n !== reads.current) return;
        setSlot({
          state: "failed",
          code: errorCode(err),
          own: ownSentence(err),
        });
      },
    );
  };
  const onInterval = (text: string) => {
    setIntervalText(text);
    setRefused((r) => ({ ...r, interval: undefined }));
    rest();
    reads.current++;
    const trimmed = text.trim();
    if (trimmed === "") {
      setSlot({ state: "empty" });
    } else if (schedule && trimmed === schedule.interval) {
      setSlot({ state: "kept" });
    } else {
      setSlot({ state: "reading" });
      timer.current = setTimeout(() => read(trimmed), PARSE_DELAY_MS);
    }
  };

  // The model: the one picked (an edited schedule's own at first), else
  // where a new one begins. choice is it in the catalog; an edited
  // schedule's model the catalog no longer lists stays as it is.
  const begin = !picked && catalog ? firstChoice(catalog) : undefined;
  const provider = picked?.provider ?? begin?.provider.provider;
  const modelId = picked?.model ?? begin?.model.id;
  const providerInfo = catalog?.providers.find((p) => p.provider === provider);
  const modelInfo = providerInfo?.models.find((m) => m.id === modelId);
  const choice: Choice | undefined =
    providerInfo && modelInfo
      ? { provider: providerInfo, model: modelInfo }
      : undefined;
  const offeredEfforts = efforts(choice?.provider, choice?.model);
  // Without the model's entry nothing is known about its efforts: an edited
  // schedule keeps the one it has.
  const chosenEffort = !choice
    ? effort
    : effort && offeredEfforts.includes(effort)
      ? effort
      : offeredEfforts.length > 0
        ? defaultEffort(choice.provider, {}, choice.model)
        : undefined;
  // A schedule never runs in plan: it would wait for an approval forever.
  const modes = (catalog?.modes ?? []).filter(
    (m) => m in modeKeys && m !== "plan",
  );
  const chosenMode: PermissionMode =
    mode ?? (modes.includes("auto") || modes.length === 0 ? "auto" : modes[0]);
  // One mode left to run in is no choice: no field then, like the credential.
  // A schedule in a mode no longer offered still shows it, to be changed.
  const pickMode =
    modes.length > 1 || (modes.length > 0 && !modes.includes(chosenMode));
  const auths = choice?.provider.claudeAuths ?? [];
  const chosenAuth =
    provider !== "claude"
      ? undefined
      : !choice
        ? auth
        : auth && auths.includes(auth)
          ? auth
          : defaultAuth(choice.provider);
  const authOptions = options.auths(auths);

  const promptLength = prompt.trim().length;
  const canSave =
    !saving &&
    promptLength > 0 &&
    promptLength <= PROMPT_MAX &&
    projectIds.length > 0 &&
    provider !== undefined &&
    modelId !== undefined &&
    (slot.state === "ready" || slot.state === "kept");

  const sameIds = (a: readonly string[], b: readonly string[]) =>
    a.length === b.length && a.every((id, i) => id === b[i]);

  const submit = (e: FormEvent) => {
    e.preventDefault();
    if (!canSave || provider === undefined || modelId === undefined) return;
    const drawn = slot.state === "ready" ? slot.preview : undefined;
    let call: Promise<Schedule>;
    if (schedule) {
      const body: ScheduleUpdate = {};
      // An owner's name cleared is sent empty: Flow names it again.
      if (name.trim() !== (flowNamed ? "" : schedule.name)) {
        body.name = name.trim();
      }
      if (prompt.trim() !== schedule.prompt) body.prompt = prompt.trim();
      if (!sameIds(projectIds, schedule.projectIds)) {
        body.projectIds = projectIds;
      }
      if (provider !== schedule.provider || modelId !== schedule.model) {
        body.provider = provider;
        body.model = modelId;
      }
      if (chosenAuth && chosenAuth !== schedule.claudeAuth) {
        body.claudeAuth = chosenAuth;
      }
      if ((chosenEffort ?? "default") !== schedule.effort) {
        body.effort = chosenEffort ?? "default";
      }
      if (chosenMode !== schedule.mode) body.mode = chosenMode;
      if (drawn) {
        body.interval = drawn.interval;
        body.template = drawn.template;
        body.cron = drawn.cron;
      }
      if (Object.keys(body).length === 0) {
        onClose();
        return;
      }
      call = updateSchedule(schedule.id, body);
    } else {
      if (!drawn) return;
      call = createSchedule({
        ...(name.trim() !== "" ? { name: name.trim() } : {}),
        prompt: prompt.trim(),
        projectIds,
        provider,
        ...(chosenAuth ? { claudeAuth: chosenAuth } : {}),
        model: modelId,
        ...(chosenEffort ? { effort: chosenEffort } : {}),
        mode: chosenMode,
        interval: drawn.interval,
        template: drawn.template,
        cron: drawn.cron,
      });
    }
    setSaving(true);
    setFailed(null);
    setRefused({});
    call.then(onSaved, (err: unknown) => {
      setSaving(false);
      const code = errorCode(err);
      const field =
        err instanceof ApiError && err.field ? fieldOf[err.field] : undefined;
      const own = ownSentence(err);
      if (own || (field === "interval" && code !== "invalid_request")) {
        // The text itself was refused, or the zone it is read in: said like
        // a failed read.
        setSlot({ state: "failed", code, own });
      } else if (field && code === "invalid_request") {
        setRefused({ [field]: true });
      } else {
        setFailed(code);
      }
    });
  };

  const onKeyDown = (e: KeyboardEvent<HTMLFormElement>) => {
    if (e.key === "Escape") {
      e.preventDefault();
      e.stopPropagation();
      onClose();
      return;
    }
    if (e.key !== "Tab") return;
    // aria-modal: Tab goes round the dialog, never to the page behind it.
    const all = [...e.currentTarget.querySelectorAll<HTMLElement>(FOCUSABLE)];
    if (all.length === 0) return;
    const at = document.activeElement;
    if (e.shiftKey && (at === all[0] || at === e.currentTarget)) {
      e.preventDefault();
      all[all.length - 1].focus();
    } else if (!e.shiftKey && at === all[all.length - 1]) {
      e.preventDefault();
      all[0].focus();
    }
  };

  const refusal = (f: Field) =>
    refused[f] ? (
      <span className="err" role="alert">
        {t(invalidKeys[f])}
      </span>
    ) : null;
  const modelText = choice?.model.label ?? modelId ?? "";
  const modeText =
    chosenMode in modeKeys
      ? t(modeKeys[chosenMode].label, { ns: "composer" })
      : chosenMode;
  const effortText = chosenEffort
    ? t(effortKeys[chosenEffort], { ns: "composer" })
    : "";
  const nameId = `${uid}-name`;
  const nameHintId = `${uid}-name-hint`;
  const promptId = `${uid}-prompt`;
  const whenId = `${uid}-when`;
  const slotId = `${uid}-slot`;

  return createPortal(
    <div
      className="sch-dlg-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <form
        className="sch-dlg"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        noValidate
        onSubmit={submit}
        onKeyDown={onKeyDown}
      >
        <h2 id={titleId} className="sch-dlg-title">
          {t(schedule ? "editTitle" : "newTitle")}
        </h2>
        <div className="field">
          <label htmlFor={nameId}>{t("name")}</label>
          <input
            id={nameId}
            className="input"
            type="text"
            autoComplete="off"
            autoFocus
            maxLength={NAME_MAX}
            placeholder={t("namePlaceholder")}
            aria-invalid={refused.name || undefined}
            aria-describedby={refused.name ? undefined : nameHintId}
            value={name}
            onChange={(e) => {
              setName(e.target.value);
              setRefused((r) => ({ ...r, name: undefined }));
            }}
          />
          {refusal("name") ?? (
            <span id={nameHintId} className="hint">
              {flowNamed && schedule
                ? t("nameHintWritten", { name: schedule.name })
                : t("nameHint")}
            </span>
          )}
        </div>
        <ProjectPicker
          projects={offered}
          hidden={projects.length - offered.length}
          value={projectIds}
          onChange={setProjectIds}
          error={refused.projects ? t("invalidProjects") : undefined}
        />
        {catalogState.state === "loading" && (
          <p className="sch-catalog" role="status">
            {t("catalogLoading")}
          </p>
        )}
        {catalogState.state === "failed" && (
          <div className="sch-catalog" role="alert">
            <span>
              {t("catalogFailed")} {t(catalogState.error, { ns: "errors" })}
            </span>
            <button type="button" className="btn sm" onClick={retry}>
              {t("retry")}
            </button>
          </div>
        )}
        {catalog && provider === undefined && (
          <p className="sch-catalog" role="alert">
            {t("noAgent")}
          </p>
        )}
        {catalog && provider !== undefined && modelId !== undefined && (
          <div className="sch-three">
            <div className="field">
              <span className="label">{t("model")}</span>
              <Picker
                className="input sch-sel"
                placement="down"
                label={t("fieldOf", { field: t("model"), value: modelText })}
                value={choiceKey(provider, modelId)}
                options={options.models(catalog, { compositions: false })}
                onChange={(key) => {
                  setPicked(parseChoiceKey(key));
                  setRefused((r) => ({ ...r, model: undefined }));
                }}
              >
                <span className="sch-sel-t">{modelText}</span>
              </Picker>
              {refusal("model")}
            </div>
            {chosenEffort && offeredEfforts.length > 0 && (
              <div className="field">
                <span className="label">{t("effort")}</span>
                <Picker
                  className="input sch-sel"
                  placement="down"
                  label={t("fieldOf", {
                    field: t("effort"),
                    value: effortText,
                  })}
                  value={chosenEffort}
                  options={options.efforts(offeredEfforts)}
                  onChange={setEffort}
                >
                  <span className="sch-sel-t">{effortText}</span>
                </Picker>
              </div>
            )}
            {pickMode && (
              <div className="field">
                <span className="label">{t("mode")}</span>
                <Picker
                  className="input sch-sel"
                  placement="down"
                  label={t("fieldOf", { field: t("mode"), value: modeText })}
                  value={chosenMode}
                  options={options.modes(modes, choice?.provider)}
                  onChange={(m) => {
                    setMode(m);
                    setRefused((r) => ({ ...r, mode: undefined }));
                  }}
                >
                  <span className="sch-sel-t">{modeText}</span>
                </Picker>
                {refusal("mode")}
              </div>
            )}
            {authOptions.length > 1 && chosenAuth && (
              <div className="field">
                <span className="label">{t("credential")}</span>
                <Picker
                  className="input sch-sel"
                  placement="down"
                  label={t("fieldOf", {
                    field: t("credential"),
                    value: t(authKeys[chosenAuth], { ns: "composer" }),
                  })}
                  value={chosenAuth}
                  options={authOptions}
                  onChange={setAuth}
                >
                  <span className="sch-sel-t">
                    {t(authKeys[chosenAuth], { ns: "composer" })}
                  </span>
                </Picker>
              </div>
            )}
          </div>
        )}
        <div className="field">
          <label htmlFor={promptId}>{t("prompt")}</label>
          <textarea
            id={promptId}
            className="input prose"
            rows={5}
            aria-invalid={
              refused.prompt || promptLength > PROMPT_MAX || undefined
            }
            value={prompt}
            onChange={(e) => {
              setPrompt(e.target.value);
              setRefused((r) => ({ ...r, prompt: undefined }));
            }}
          />
          <div className="field-foot">
            {refusal("prompt") ?? (
              <span className="hint">{t("promptHint")}</span>
            )}
            <span
              className={promptLength > PROMPT_MAX ? "count over" : "count"}
            >
              {t("promptCount", {
                n: formatNumber(promptLength),
                max: formatNumber(PROMPT_MAX),
              })}
            </span>
          </div>
        </div>
        <div className="field">
          <label htmlFor={whenId}>{t("when")}</label>
          <input
            id={whenId}
            className="input"
            type="text"
            autoComplete="off"
            placeholder={t("whenPlaceholder")}
            aria-invalid={
              slot.state === "failed" || refused.interval || undefined
            }
            aria-describedby={slotId}
            value={interval}
            onChange={(e) => onInterval(e.target.value)}
          />
          <div id={slotId} className="sch-slot" aria-live="polite">
            {refusal("interval")}
            {slot.state === "reading" && (
              <span className="hint">{t("previewLoading")}</span>
            )}
            {slot.state === "failed" && (
              <span className="err">
                {slot.own ? t(slot.own) : t(slot.code, { ns: "errors" })}
              </span>
            )}
            {(slot.state === "ready" ||
              (slot.state === "kept" && schedule)) && (
              <div className="sch-preview">
                <button
                  type="button"
                  className="sch-link"
                  onClick={() => read(interval.trim())}
                >
                  {t("anotherSlot")}
                </button>
                <Joined
                  parts={
                    slot.state === "ready"
                      ? [slot.preview.summary, slot.preview.timeZone]
                      : [schedule?.summary, schedule?.timeZone]
                  }
                />
                <NextRuns
                  runs={
                    slot.state === "ready"
                      ? slot.preview.nextRuns
                      : schedule?.nextRunAt
                        ? [schedule.nextRunAt]
                        : []
                  }
                />
              </div>
            )}
          </div>
        </div>
        {failed && (
          <p className="page-error" role="alert">
            {t(failed, { ns: "errors" })}
          </p>
        )}
        <div className="sch-dlg-foot">
          <button type="button" className="btn" onClick={onClose}>
            {t("cancel")}
          </button>
          <button type="submit" className="btn primary" disabled={!canSave}>
            {saving ? t("saving") : t(schedule ? "save" : "create")}
          </button>
        </div>
      </form>
    </div>,
    document.body,
  );
}

// NextRuns is the line of the next runs under a slot.
function NextRuns({ runs }: { runs: readonly string[] }) {
  const { t } = useTranslation("schedules");
  const sep = useSeparator();
  if (runs.length === 0) return null;
  return (
    <div className="next">
      {t("previewNext", {
        runs: runs.map((r) => formatDateTime(new Date(r))).join(sep),
      })}
    </div>
  );
}
