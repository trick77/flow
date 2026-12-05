import { useTranslation } from "react-i18next";

import type { Sandbox, SandboxStep } from "../api/types.gen";

// stepKeys name each step of a bring-up or a project's setup.
const stepKeys = {
  create: "sandboxStepCreate",
  start: "sandboxStepStart",
  connect: "sandboxStepConnect",
  flowd: "sandboxStepFlowd",
  env: "sandboxStepEnv",
  checkout: "sandboxStepCheckout",
  setup_script: "sandboxStepSetupScript",
} as const satisfies Record<SandboxStep, string>;

// useSandboxStep is the sentence for the step the sandbox runs now, or null
// while none runs (or one this UI does not know).
export function useSandboxStep() {
  const { t } = useTranslation("shell");
  return (sb?: Pick<Sandbox, "step" | "stepRepo">): string | null => {
    const key = sb?.step ? stepKeys[sb.step] : undefined;
    return key ? t(key, { repo: sb?.stepRepo ?? "" }) : null;
  };
}
