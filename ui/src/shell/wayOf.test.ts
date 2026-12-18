import { compositionShortKey, ladderOf, wayOf } from "./wayOf";

describe("wayOf", () => {
  it("names the way the owner started a session", () => {
    expect(wayOf({ kind: "spec" })).toBe("spec");
    expect(wayOf({ kind: "spec", fromSpec: false })).toBe("spec");
    expect(wayOf({ kind: "build" })).toBe("adhoc");
    expect(wayOf({})).toBe("adhoc");
    expect(wayOf({ kind: "build", fromSpec: true })).toBe("planned");
    expect(wayOf({ kind: "build", fromSpec: true, role: "orchestrator" })).toBe(
      "reviewed",
    );
    // From before an orchestrated build needed a spec.
    expect(wayOf({ role: "orchestrator" })).toBe("reviewed");
  });

  it("names none for a session another one started, whatever it carries", () => {
    expect(wayOf({ parentId: "p" })).toBeUndefined();
    expect(wayOf({ parentId: "p", fromSpec: true })).toBeUndefined();
    expect(
      wayOf({ parentId: "p", role: "orchestrator", fromSpec: true }),
    ).toBeUndefined();
    expect(
      wayOf({ reviewRole: "plan-reviewer", kind: "spec" }),
    ).toBeUndefined();
  });
});

describe("ladderOf", () => {
  it("reads what guards the work from the session's facts", () => {
    const l = (plan: boolean, check: boolean, review: boolean) => ({
      plan,
      check,
      review,
    });
    expect(ladderOf({ kind: "spec" })).toEqual(l(true, true, false));
    expect(ladderOf({ kind: "build" })).toEqual(l(false, false, false));
    expect(ladderOf({ fromSpec: true })).toEqual(l(true, true, false));
    expect(ladderOf({ fromSpec: true, role: "orchestrator" })).toEqual(
      l(true, true, true),
    );
    expect(ladderOf({ role: "orchestrator" })).toEqual(l(false, false, true));
  });
});

describe("compositionShortKey", () => {
  it("names the known compositions, none for one this UI does not know", () => {
    expect(compositionShortKey("orchestrated")).toBe("wayCompositionClaude");
    expect(compositionShortKey(undefined)).toBe("wayCompositionClaude");
    expect(compositionShortKey("orchestrated-opencode")).toBe(
      "wayCompositionDeepseek",
    );
    expect(compositionShortKey("orchestrated-mimo")).toBe("wayCompositionMimo");
    expect(compositionShortKey("orchestrated-next")).toBeUndefined();
  });
});
