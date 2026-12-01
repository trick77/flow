import { useState } from "react";

import { errorCode, sandboxAction } from "../api";
import type { ErrorCode } from "../api/types.gen";

// useSandboxStart is the Start button of a sandbox that does not run: start
// asks the server, starting holds until the caller remounts on the next
// state (from the app stream), failed is the error a refused start gave.
export function useSandboxStart(projectId: string): {
  starting: boolean;
  failed: ErrorCode | null;
  start: () => void;
} {
  const [starting, setStarting] = useState(false);
  const [failed, setFailed] = useState<ErrorCode | null>(null);
  const start = () => {
    setStarting(true);
    setFailed(null);
    sandboxAction(projectId, "start").catch((err: unknown) => {
      setFailed(errorCode(err));
      setStarting(false);
    });
  };
  return { starting, failed, start };
}
