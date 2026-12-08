import { describe, expect, it } from "vitest";

import {
  BAD_SECRET_REQUEST,
  badSecretRequest,
  permissionResult,
  REQUEST_SECRET_TOOL,
  validName,
} from "./requests.js";
import { fixtureLines } from "./testing/schema.js";

type Case = { case: string } & (
  | {
      fn: "request";
      in: Record<string, unknown>;
      // How often in.purpose stands, once when left out.
      purposeTimes?: number;
      // What the agent hears at once, null when the owner is asked.
      out: string | null;
    }
  | { fn: "name"; in: string; out: boolean }
  // in: the owner's note.
  | { fn: "declined"; in: string; out: string }
);

// One fixture for both adapters: the Go rules
// (backend/internal/opencode/requests.go) read the same lines.
const cases = fixtureLines<Case>("secretrequest.jsonl");

describe("shared secret request fixture", () => {
  it("covers every rule", () => {
    expect(new Set(cases.map((c) => c.fn))).toEqual(
      new Set(["request", "name", "declined"]),
    );
  });

  it("keeps which requests are refused, and the message", () => {
    for (const c of cases) {
      if (c.fn !== "request") continue;
      const input = { ...c.in };
      if (c.purposeTimes !== undefined)
        input.purpose = String(input.purpose).repeat(c.purposeTimes);
      const refused = badSecretRequest(REQUEST_SECRET_TOOL, input);
      expect(refused ? BAD_SECRET_REQUEST : null, c.case).toBe(c.out);
    }
  });

  it("keeps the valid names", () => {
    for (const c of cases) {
      if (c.fn !== "name") continue;
      expect(validName(c.in), c.case).toBe(c.out);
    }
  });

  it("keeps the message of a declined request", () => {
    for (const c of cases) {
      if (c.fn !== "declined") continue;
      const r = permissionResult(
        {
          requestId: "r1",
          toolName: REQUEST_SECRET_TOOL,
          toolUseID: "toolu_1",
          input: {},
        },
        { requestId: "r1", decision: "deny", message: c.in },
      );
      expect(r, c.case).toEqual({ behavior: "deny", message: c.out });
    }
  });
});
