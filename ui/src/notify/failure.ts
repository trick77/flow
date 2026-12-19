import type { ErrorCode } from "../api/types.gen";
import i18n from "../i18n";
import { show, type Notice } from "./store";

// Why an action failed: the finished sentence, or an API error's code, whose
// sentence the errors namespace holds.
type Why = string | { code: ErrorCode };

// failureNotice is a failed action's notice. i18n's own t, not a hook's:
// failures are told from callbacks too.
export function failureNotice(why: Why): Notice {
  return {
    title: i18n.t("actionFailed", { ns: "notify" }),
    body: typeof why === "string" ? why : i18n.t(why.code, { ns: "errors" }),
    icon: "alert",
    error: true,
  };
}

// showFailure puts it up in the action's slot; the action clears the slot
// when it is tried again.
export function showFailure(slot: string, why: Why): void {
  show(slot, failureNotice(why));
}
