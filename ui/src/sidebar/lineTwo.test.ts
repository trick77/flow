import { describe, expect, it } from "vitest";

import type { Course, SessionSummary } from "../api/types.gen";
import type { Row } from "./group";
import { firstSentence, lineTwo } from "./lineTwo";

const at = "2026-12-13T10:00:00Z";

const s = (over: Partial<SessionSummary> = {}): SessionSummary => ({
  id: "s",
  projectId: "p",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status: "idle",
  unseen: false,
  repos: ["a"],
  branch: "flow/b",
  backgroundTasks: 0,
  lastActivityAt: at,
  createdAt: at,
  ...over,
});

const row = (
  over: Partial<SessionSummary> = {},
  children: SessionSummary[] = [],
): Row => ({ session: s(over), children });

const course: Course = {
  steps: [{ id: "units", state: "running", round: 1 }],
};
const kid = s({ id: "k", parentId: "s", status: "working" });

describe("lineTwo", () => {
  it("names what a waiting session waits for", () => {
    expect(
      lineTwo(row({ status: "question", waitingFor: "go on?" }), false),
    ).toEqual({ kind: "waiting", status: "question", text: "go on?" });
    expect(
      lineTwo(row({ status: "approval", waitingFor: "Bash: ls" }), false),
    ).toEqual({ kind: "waiting", status: "approval", text: "Bash: ls" });
  });

  it("still leads with the wait when its text is not known", () => {
    expect(lineTwo(row({ status: "plan" }), false)).toEqual({
      kind: "waiting",
      status: "plan",
      text: undefined,
    });
  });

  it("shows the course", () => {
    expect(lineTwo(row({ course }), false)).toEqual({ kind: "course", course });
  });

  it("shows a spec's plan facts once approved, never its course", () => {
    expect(lineTwo(row({ course, kind: "spec" }), false).kind).toBe("branch");
    const r = row({ course, kind: "spec", specApprovedAt: at, builtBy: "b" });
    expect(lineTwo(r, false)).toEqual({
      kind: "spec",
      spec: r.session,
      superseded: false,
    });
    expect(lineTwo({ ...r, superseded: true }, false)).toEqual({
      kind: "spec",
      spec: r.session,
      superseded: true,
    });
  });

  it("names the running child only while folded", () => {
    expect(lineTwo(row({}, [kid]), false)).toEqual({
      kind: "busy",
      child: kid,
      more: 0,
    });
    expect(lineTwo(row({}, [kid]), true).kind).toBe("branch");
  });

  it("shows a working turn, what is queued and background tasks", () => {
    expect(
      lineTwo(
        row({
          status: "working",
          turnStartedAt: at,
          queued: 2,
          backgroundTasks: 1,
        }),
        false,
      ),
    ).toEqual({ kind: "live", turnStartedAt: at, queued: 2, bg: 1 });
  });

  it("keeps the turn time of a queued call: its turn runs on", () => {
    expect(
      lineTwo(row({ status: "queued", turnStartedAt: at }), false),
    ).toEqual({ kind: "live", turnStartedAt: at, queued: 0, bg: 0 });
  });

  it("counts background tasks of an idle session as live, with no turn time", () => {
    expect(
      lineTwo(
        row({ status: "done", backgroundTasks: 2, turnStartedAt: at }),
        false,
      ),
    ).toEqual({ kind: "live", turnStartedAt: undefined, queued: 0, bg: 2 });
  });

  it("shows the recap's first sentence", () => {
    expect(
      lineTwo(row({ recap: "Raised the timeout. PR #241 open." }), false),
    ).toEqual({ kind: "recap", text: "Raised the timeout." });
  });

  it("shows the branch, and how many more repositories", () => {
    expect(lineTwo(row({ repos: ["a", "b", "c"] }), false)).toEqual({
      kind: "branch",
      branch: "flow/b",
      more: 2,
    });
  });

  it("says no repository when nothing else is there", () => {
    expect(lineTwo(row({ repos: [], branch: "" }), false)).toEqual({
      kind: "noRepo",
    });
  });

  it("takes the first source in order when several apply", () => {
    const all = {
      course,
      specId: "sp",
      turnStartedAt: at,
      recap: "Did it.",
    };
    expect(
      lineTwo(
        row({ ...all, status: "question", waitingFor: "x?" }, [kid]),
        false,
      ).kind,
    ).toBe("waiting");
    expect(lineTwo(row({ ...all, status: "working" }, [kid]), false).kind).toBe(
      "course",
    );
    const noCourse = { ...all, course: undefined, status: "working" as const };
    expect(lineTwo(row(noCourse, [kid]), false).kind).toBe("busy");
    expect(lineTwo(row(noCourse), false).kind).toBe("live");
    expect(lineTwo(row({ recap: "Did it." }), false).kind).toBe("recap");
  });
});

describe("firstSentence", () => {
  it("ends at the first sentence's end or line's end", () => {
    expect(firstSentence("One. Two.")).toBe("One.");
    expect(firstSentence("Is it? Yes.")).toBe("Is it?");
    expect(firstSentence("v1.2 shipped\nmore")).toBe("v1.2 shipped");
    expect(firstSentence("Used the API (e.g. for retries). Done.")).toBe(
      "Used the API (e.g. for retries).",
    );
  });
});
