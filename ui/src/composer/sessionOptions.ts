import { useTranslation } from "react-i18next";

import type {
  AgentCatalog,
  ClaudeAuth,
  PermissionMode,
  ProviderInfo,
} from "../api/types.gen";
import {
  ORCHESTRATED,
  useAgentName,
  useCompositionName,
} from "../shell/agents";
import { choiceKey, compositionModels } from "./catalog";
import { authKeys, modeHintKey, modeKeys } from "./modes";
import type { PickerOption } from "./Picker";

// useSessionOptions builds the choices a session starts with as Picker
// options, in the composer's words: New session's pickers and a schedule's
// form offer the same ones.
export function useSessionOptions() {
  const { t } = useTranslation("composer");
  const agentName = useAgentName();
  const compositionName = useCompositionName();

  // models are every agent's models under the agent's name, by choiceKey;
  // with compositions, each agent's compositions after its models. One an
  // agent cannot run now is listed disabled, saying what it lacks. spec keeps
  // only the models a spec session may run on now: no disabled rows, since
  // what such a model lacks is its reviewer's key, not its own.
  // compositionsOff lists the compositions disabled: orchestrating starts
  // from a ready spec, and none is picked (the menu's note says so).
  const models = (
    catalog: AgentCatalog | undefined,
    {
      compositions,
      compositionsOff = false,
      spec = false,
    }: { compositions: boolean; compositionsOff?: boolean; spec?: boolean },
  ): PickerOption<string>[] =>
    (catalog?.providers ?? []).flatMap((p) => {
      if (spec) {
        if (!p.available) return [];
        const group = agentName(p.provider);
        return p.models
          .filter((m) => m.spec === true)
          .map((m) => ({
            value: choiceKey(p.provider, m.id),
            label: m.label,
            description: m.via ?? undefined,
            group,
          }));
      }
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
        ...(compositions ? (p.compositions ?? []) : []).map((c) => ({
          value: choiceKey(p.provider, c.id),
          label: compositionName(c.id),
          description: c.available
            ? compositionModels(catalog, c).join(", ")
            : // With Claude there, only a mixed composition's OpenCode key
              // can be missing.
              p.available && c.id !== ORCHESTRATED
              ? t("agentNoKey")
              : unavailable,
          disabled: !p.available || !c.available || compositionsOff,
          group,
        })),
      ];
    });

  // modes: no agent picked yet gives the default hints; a picked agent what
  // it declares, none for auto and plan while that is unknown.
  const modes = (
    list: readonly PermissionMode[],
    provider: ProviderInfo | undefined,
  ): PickerOption<PermissionMode>[] =>
    list.map((m) => {
      const hint = provider
        ? modeHintKey(m, provider.capabilities)
        : modeKeys[m].hint;
      return {
        value: m,
        label: t(modeKeys[m].label),
        description: hint && t(hint),
      };
    });

  const auths = (list: readonly ClaudeAuth[]): PickerOption<ClaudeAuth>[] =>
    list
      .filter((a) => a in authKeys)
      .map((a) => ({ value: a, label: t(authKeys[a]) }));

  return { models, modes, auths };
}
