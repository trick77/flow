import { viewReady, type ReadyInput } from "./ready";

const input = (over: Partial<ReadyInput> = {}): ReadyInput => ({
  down: false,
  kind: "standard",
  log: { ended: true, previewing: false },
  detail: "answered",
  late: false,
  capped: false,
  ...over,
});
const none = { ended: false, previewing: false };
const preview = { ended: false, previewing: true };

describe("viewReady", () => {
  it.each<[string, Partial<ReadyInput>, boolean]>([
    ["the log read back", {}, true],
    ["the log still read", { log: none }, false],
    ["the log's preview", { log: preview }, true],
    ["a child's log read back", { kind: "child" }, true],
    ["a child's log still read", { kind: "child", log: none }, false],
    ["a spec undecided", { kind: "spec", decided: false }, false],
    ["a spec decided", { kind: "spec", decided: true }, true],
    [
      "a spec decided by the preview",
      { kind: "spec", decided: true, log: preview },
      true,
    ],
    [
      "an orchestrator with its usage",
      { kind: "orchestrator", usage: "answered" },
      true,
    ],
    [
      "an orchestrator whose usage failed",
      { kind: "orchestrator", usage: "failed" },
      true,
    ],
    [
      "an orchestrator without its usage",
      { kind: "orchestrator", usage: "reading" },
      false,
    ],
    [
      "an orchestrator's preview",
      { kind: "orchestrator", usage: "answered", log: preview },
      false,
    ],
    ["the detail still read", { detail: "reading" }, false],
    ["the detail failed", { detail: "failed" }, true],
    ["the deploys still read", { deploys: "reading" }, false],
    ["the previews still read", { previews: "reading" }, false],
    ["a source late", { previews: "reading", late: true }, true],
    ["the log late", { log: none, late: true }, false],
    ["a spec undecided, late", { kind: "spec", late: true }, false],
    ["nothing at all, capped", { log: none, capped: true }, true],
    ["the sandbox down", { log: none, detail: "reading", down: true }, true],
  ])("%s", (_, over, want) => {
    expect(viewReady(input(over))).toBe(want);
  });
});
