import { useState, type KeyboardEvent } from "react";

import { errorCode, replyPlan } from "../api";
import type { ErrorCode, PlanAnswer } from "../api/types.gen";
import type { PermissionMode } from "../contract/events.gen";
import { isComposingKey } from "../shell/composingKey";
import type { PlanItem } from "./fold";

// usePlanReply is the owner's answer to a plan: approve, or send back with a
// note (asking: its field is open). plan may go (resolved) or change to the
// next one under the same view: the note and the failure belong to one plan.
export function usePlanReply(sessionId: string, plan: PlanItem | undefined) {
  const [asking, setAsking] = useState(false);
  const [feedback, setFeedback] = useState("");
  // The request answered here.
  const [answered, setAnswered] = useState<string | null>(null);
  const [failed, setFailed] = useState<{
    planId: string;
    code: ErrorCode;
  } | null>(null);
  const planId = plan?.request.requestId;
  const [notedFor, setNotedFor] = useState(planId);
  if (planId !== undefined && planId !== notedFor) {
    setNotedFor(planId);
    setAsking(false);
    setFeedback("");
  }
  // A refusal can come after the next plan: it is not that one's.
  const error = failed && failed.planId === notedFor ? failed.code : null;
  // An answered plan that is gone counts as decided until release; the next
  // plan is free.
  const decided =
    answered !== null && (planId === undefined || answered === planId);

  const reply = (answer: PlanAnswer) => {
    if (planId === undefined) return;
    setAnswered(planId);
    setFailed(null);
    replyPlan(sessionId, planId, answer).catch((err: unknown) => {
      setAnswered((a) => (a === planId ? null : a));
      setFailed({ planId, code: errorCode(err) });
    });
  };
  const reject = (text: string) =>
    reply({ decision: "rejected", ...(text === "" ? {} : { feedback: text }) });
  const sendFeedback = () => reject(feedback.trim());

  return {
    asking,
    setAsking,
    feedback,
    setFeedback,
    decided,
    error,
    release: () => setAnswered(null),
    // mode: what the session continues in; none, the host picks.
    approve: (mode?: PermissionMode) =>
      reply({ decision: "approved", ...(mode && { mode }) }),
    reject,
    sendFeedback,
    onFeedbackKey: (e: KeyboardEvent<HTMLTextAreaElement>) => {
      if (e.repeat || isComposingKey(e)) return;
      if (e.key !== "Enter" || e.shiftKey) return;
      e.preventDefault();
      // A bare rejection goes only through the button.
      if (!decided && feedback.trim() !== "") sendFeedback();
    },
  };
}
