import { useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, updateSession } from "../api";
import type {
  AgentCatalog,
  Effort,
  ErrorCode,
  PermissionMode,
  Provider,
  SessionKind,
  SessionRole,
  SessionUpdate,
} from "../api/types.gen";
import { useAgentName, useCompositionName } from "../shell/agents";
import { Icon } from "../shell/Icon";
import { aboveCap, modelLabel, ranLabel } from "./catalog";
import { modeHintKey, modeKeys } from "./modes";
import { Picker, type PickerOption } from "./Picker";

// The fields the pickers change, as the answer gave them back. The effort is
// never picked: it only comes back reset to default.
export type SettingsPatch = Pick<SessionUpdate, "model" | "effort" | "mode">;

export type SessionSettings = {
  // The change under way, shown until the answer.
  pending: SettingsPatch;
  change: (update: Pick<SettingsPatch, "model" | "mode">) => void;
};

// useSessionSettings changes a session's model and mode: a change shows at
// once (pending) and is sent as updateSession; the answer's values go to
// onUpdated, a refusal puts the old value back and goes to onError. The
// composer holds it: its pickers and its Shift+Tab change the same way.
// The UI offers no effort: a session still on another one (picked when the UI
// had the choice) is put back to default with its next change; an absent
// effort reads as default. Not an orchestrator: it runs on its composition's
// effort and the server refuses another (conflict).
export function useSessionSettings(
  sessionId: string,
  session: { effort?: Effort; role?: SessionRole },
  onUpdated: ((fields: SettingsPatch) => void) | undefined,
  onError: (code: ErrorCode | null) => void,
): SessionSettings {
  const [pending, setPending] = useState<SettingsPatch>({});
  const resetEffort =
    session.effort !== undefined &&
    session.effort !== "default" &&
    session.role !== "orchestrator";
  const change = (update: Pick<SettingsPatch, "model" | "mode">) => {
    setPending((p) => ({ ...p, ...update }));
    onError(null);
    updateSession(
      sessionId,
      resetEffort ? { ...update, effort: "default" } : update,
    ).then(
      (s) => {
        setPending({});
        onUpdated?.({
          ...(update.model !== undefined ? { model: s.summary.model } : {}),
          ...(resetEffort ? { effort: s.summary.effort ?? "default" } : {}),
          ...(update.mode !== undefined ? { mode: s.summary.mode } : {}),
        });
      },
      (err: unknown) => {
        setPending({});
        onError(errorCode(err));
      },
    );
  };
  return { pending, change };
}

// settingsBusy: a change is under way; no other starts meanwhile.
export function settingsBusy(pending: SettingsPatch): boolean {
  return pending.model !== undefined || pending.mode !== undefined;
}

// SessionPickers are a running session's model and permission mode in the row
// under the composer, changed through settings. Only the session's own
// agent's models are offered (a session cannot change agent); modes above the
// cap are disabled. No effort is offered (see useSessionSettings).
// The model changes between turns (docs/events.md, "Model per turn"): picked
// while one runs, it applies to the next, and the menu says so.
// Without a catalog they are a read-only display.
// An orchestrated session's model is fixed by its role: it shows read-only as
// its composition's name, the mode still changes.
// A spec session (kind spec) stays in plan under its cap: no mode picker,
// only the models that can write a spec (the server refuses another), its
// kind named quietly before the model.
// A build from a spec (fromSpec) runs in auto, never in plan: its mode shows
// read-only; one still in plan from before the rule can only go to auto.
export function SessionPickers({
  provider,
  role,
  composition,
  kind,
  model,
  ran,
  mode,
  modeCap,
  fromSpec = false,
  catalog,
  turnRunning,
  settings: { pending, change },
}: {
  provider: Provider;
  role?: SessionRole;
  composition?: string;
  kind?: SessionKind;
  model: string;
  // The models the last ended turn ran on (Folded.ran).
  ran?: readonly string[];
  mode: PermissionMode;
  modeCap?: PermissionMode;
  fromSpec?: boolean;
  catalog?: AgentCatalog;
  turnRunning: boolean;
  settings: SessionSettings;
}) {
  const { t } = useTranslation("composer");
  const { t: tc } = useTranslation("common");
  const agentName = useAgentName();
  const shownModel = pending.model ?? model;
  const shownMode = pending.mode ?? mode;
  // A pending change names the family: it has not run yet.
  const label =
    pending.model === undefined
      ? ranLabel(catalog, provider, shownModel, ran)
      : modelLabel(catalog, provider, shownModel);

  const busy = settingsBusy(pending);
  const spec = kind === "spec";
  const providerInfo = catalog?.providers.find((p) => p.provider === provider);
  const modelOptions: PickerOption<string>[] = (providerInfo?.models ?? [])
    .filter((m) => !spec || m.spec === true)
    .map((m) => ({ value: m.id, label: m.label, description: m.via }));
  const modes = (catalog?.modes ?? []).filter((m) => m in modeKeys);
  const capped = modes.some((m) => aboveCap(m, modeCap));
  const modeOptions: PickerOption<PermissionMode>[] = modes.map((m) => {
    const hint = modeHintKey(m, providerInfo?.capabilities);
    return {
      value: m,
      label: t(modeKeys[m].label),
      description: hint && t(hint),
      disabled: aboveCap(m, modeCap) || (fromSpec && m === "plan"),
    };
  });
  // Nothing to pick: a build from a spec in auto.
  const modeFixed = fromSpec && shownMode === "auto";

  const modelContent = (
    <span className="pick-label" title={label}>
      <span className="pick-model">{label}</span>
      <span className="long pick-agent">{agentName(provider)}</span>
    </span>
  );
  const modelName = t("modelOf", { model: label, agent: agentName(provider) });
  const known = shownMode in modeKeys && !spec;
  const orchestrated = role === "orchestrator";
  const orchestratedName = useCompositionName()(composition);
  // "Orchestrated · Mixed (DeepSeek)" set as a model and its agent are: the
  // second part muted, the dot from the style.
  const [floor, staff] = orchestratedName.split(/\s·\s/);
  const orchestratedContent = (
    <span className="pick-label" title={orchestratedName}>
      <span className="pick-model">{floor}</span>
      {staff && <span className="pick-agent">{staff}</span>}
    </span>
  );

  return (
    <>
      {spec && <span className="picker picker-ro pick-kind">{tc("spec")}</span>}
      {orchestrated ? (
        <span
          className="picker picker-ro"
          role="img"
          aria-label={t("modelOf", {
            model: orchestratedName,
            agent: agentName(provider),
          })}
        >
          <span aria-hidden="true">{orchestratedContent}</span>
        </span>
      ) : modelOptions.length > 0 ? (
        <Picker
          label={modelName}
          heading={agentName(provider)}
          value={shownModel}
          options={modelOptions}
          onChange={(m) => m !== shownModel && change({ model: m })}
          waiting={busy}
          note={turnRunning ? t("modelNextTurn") : undefined}
          title={turnRunning ? t("modelNextTurn") : undefined}
        >
          {modelContent}
        </Picker>
      ) : (
        <span className="picker picker-ro" role="img" aria-label={modelName}>
          <span aria-hidden="true">{modelContent}</span>
        </span>
      )}
      {known &&
        (modeOptions.length > 0 && !modeFixed ? (
          <Picker
            label={t("modeOf", { mode: t(modeKeys[shownMode].label) })}
            heading={t("mode")}
            note={capped ? t("modeCapped") : undefined}
            value={shownMode}
            options={modeOptions}
            onChange={(m) => m !== shownMode && change({ mode: m })}
            waiting={busy}
          >
            <Icon name="shield" />
            <span className="mode-t">{t(modeKeys[shownMode].label)}</span>
          </Picker>
        ) : (
          <span
            className="picker picker-ro"
            role="img"
            aria-label={t("modeOf", { mode: t(modeKeys[shownMode].label) })}
            title={modeFixed ? t("modeFromSpec") : undefined}
          >
            <Icon name="shield" />
            <span className="mode-t" aria-hidden="true">
              {t(modeKeys[shownMode].label)}
            </span>
          </span>
        ))}
    </>
  );
}
