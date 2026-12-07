import { useState } from "react";
import { useTranslation } from "react-i18next";

import { errorCode, updateSession } from "../api";
import type {
  AgentCatalog,
  Effort,
  ErrorCode,
  PermissionMode,
  Provider,
  SessionRole,
  SessionUpdate,
} from "../api/types.gen";
import {
  AgentPill,
  useAgentName,
  useCompositionName,
} from "../shell/AgentPill";
import { Icon } from "../shell/Icon";
import { aboveCap, efforts, hasOwnEfforts, modelLabel } from "./catalog";
import { effortKeys, modeHintKey, modeKeys } from "./modes";
import { Picker, type PickerOption } from "./Picker";

// The fields the pickers change, as the answer gave them back.
export type SettingsPatch = Pick<SessionUpdate, "model" | "effort" | "mode">;

export type SessionSettings = {
  // The change under way, shown until the answer.
  pending: SettingsPatch;
  change: (update: SettingsPatch) => void;
};

// useSessionSettings changes a session's model, effort and mode: a change
// shows at once (pending) and is sent as updateSession; the answer's values
// go to onUpdated, a refusal puts the old value back and goes to onError.
// The composer holds it: its pickers and its Shift+Tab change the same way.
export function useSessionSettings(
  sessionId: string,
  onUpdated: ((fields: SettingsPatch) => void) | undefined,
  onError: (code: ErrorCode | null) => void,
): SessionSettings {
  const [pending, setPending] = useState<SettingsPatch>({});
  const change = (update: SettingsPatch) => {
    setPending((p) => ({ ...p, ...update }));
    onError(null);
    updateSession(sessionId, update).then(
      (s) => {
        setPending({});
        onUpdated?.({
          ...(update.model !== undefined ? { model: s.summary.model } : {}),
          ...(update.effort !== undefined
            ? { effort: s.summary.effort ?? update.effort }
            : {}),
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
  return (
    pending.model !== undefined ||
    pending.effort !== undefined ||
    pending.mode !== undefined
  );
}

// SessionPickers are a running session's model, effort and permission mode in
// the row under the composer, changed through settings. Only the session's
// own agent's models, and the efforts of its model, are offered (a session
// cannot change agent); modes above the cap are disabled.
// Model and effort change between turns (docs/events.md, "Model per turn"):
// picked while one runs, they apply to the next, and the menu says so.
// Without a catalog they are a read-only display (no effort then).
// An orchestrated session's model and effort are fixed by its role: the
// model shows read-only as its composition's name, no effort, the mode still
// changes.
export function SessionPickers({
  provider,
  role,
  composition,
  model,
  effort = "default",
  mode,
  modeCap,
  catalog,
  turnRunning,
  settings: { pending, change },
}: {
  provider: Provider;
  role?: SessionRole;
  composition?: string;
  model: string;
  // Absent: the agent's own (a session from before efforts).
  effort?: Effort;
  mode: PermissionMode;
  modeCap?: PermissionMode;
  catalog?: AgentCatalog;
  turnRunning: boolean;
  settings: SessionSettings;
}) {
  const { t } = useTranslation("composer");
  const agentName = useAgentName();
  const shownModel = pending.model ?? model;
  const shownEffort = pending.effort ?? effort;
  const shownMode = pending.mode ?? mode;
  const label = modelLabel(catalog, provider, shownModel);

  const busy = settingsBusy(pending);
  const providerInfo = catalog?.providers.find((p) => p.provider === provider);
  const modelOptions: PickerOption<string>[] = (providerInfo?.models ?? []).map(
    (m) => ({ value: m.id, label: m.label, description: m.via }),
  );
  const modelInfo = providerInfo?.models.find((m) => m.id === shownModel);
  const offeredEfforts = efforts(providerInfo, modelInfo);
  const effortOptions: PickerOption<Effort>[] = offeredEfforts.map((e) => ({
    value: e,
    label: t(effortKeys[e]),
    description: e === "default" ? t("effortDefaultHint") : undefined,
  }));
  const effortLabel = t(effortKeys[shownEffort] ?? effortKeys.default);
  const effortName = t("effortOf", { effort: effortLabel });
  const modes = (catalog?.modes ?? []).filter((m) => m in modeKeys);
  const capped = modes.some((m) => aboveCap(m, modeCap));
  const modeOptions: PickerOption<PermissionMode>[] = modes.map((m) => {
    const hint = modeHintKey(m, providerInfo?.capabilities);
    return {
      value: m,
      label: t(modeKeys[m].label),
      description: hint && t(hint),
      warn: m === "full_access",
      disabled: aboveCap(m, modeCap),
    };
  });

  const modelContent = (
    <>
      <AgentPill provider={provider} />
      <span className="pick-label" title={label}>
        <span className="long pick-agent">{agentName(provider)}</span>
        <span className="pick-model">{label}</span>
      </span>
    </>
  );
  const modelName = t("modelOf", { agent: agentName(provider), model: label });
  const known = shownMode in modeKeys;
  const orchestrated = role === "orchestrator";
  const withEffort = !orchestrated && effortOptions.length > 0;
  // The effort is a section of the model's menu; only next to a read-only
  // model is it a picker of its own.
  const effortInModel = withEffort && modelOptions.length > 0;
  const orchestratedName = useCompositionName()(composition);

  return (
    <>
      {orchestrated ? (
        <span
          className="picker picker-ro"
          role="img"
          aria-label={t("modelOf", {
            agent: agentName(provider),
            model: orchestratedName,
          })}
        >
          <span aria-hidden="true">
            <AgentPill
              provider={provider}
              role={role}
              composition={composition}
            />
            <span>{orchestratedName}</span>
          </span>
        </span>
      ) : modelOptions.length > 0 ? (
        <Picker
          label={
            effortInModel
              ? t("modelEffortOf", { name: modelName, effort: effortLabel })
              : modelName
          }
          heading={agentName(provider)}
          value={shownModel}
          options={modelOptions}
          onChange={(m) => m !== shownModel && change({ model: m })}
          disabled={busy}
          note={turnRunning ? t("modelNextTurn") : undefined}
          title={turnRunning ? t("modelNextTurn") : undefined}
          sections={
            effortInModel
              ? [
                  {
                    key: "effort",
                    heading: t("effort"),
                    note: hasOwnEfforts(modelInfo)
                      ? undefined
                      : t("effortLowered"),
                    value: shownEffort,
                    options: effortOptions,
                    onChange: (e) =>
                      e !== shownEffort && change({ effort: e as Effort }),
                  },
                ]
              : undefined
          }
        >
          {modelContent}
          {effortInModel && shownEffort !== "default" && (
            <span className="pick-sub">{effortLabel}</span>
          )}
        </Picker>
      ) : (
        <span className="picker picker-ro" role="img" aria-label={modelName}>
          <span aria-hidden="true">{modelContent}</span>
        </span>
      )}
      {withEffort && !effortInModel && (
        <Picker
          label={effortName}
          heading={t("effort")}
          value={shownEffort}
          options={effortOptions}
          onChange={(e) => e !== shownEffort && change({ effort: e })}
          disabled={busy}
          note={turnRunning ? t("modelNextTurn") : t("effortLowered")}
          title={turnRunning ? t("modelNextTurn") : undefined}
        >
          <Icon name="gauge" />
          <span>{t(effortKeys[shownEffort] ?? effortKeys.default)}</span>
        </Picker>
      )}
      {known &&
        (modeOptions.length > 0 ? (
          <Picker
            label={t("modeOf", { mode: t(modeKeys[shownMode].label) })}
            heading={t("mode")}
            note={capped ? t("modeCapped") : undefined}
            value={shownMode}
            options={modeOptions}
            onChange={(m) => m !== shownMode && change({ mode: m })}
            disabled={busy}
          >
            <Icon name="shield" />
            <span className="mode-t">{t(modeKeys[shownMode].label)}</span>
          </Picker>
        ) : (
          <span
            className="picker picker-ro"
            role="img"
            aria-label={t("modeOf", { mode: t(modeKeys[shownMode].label) })}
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
