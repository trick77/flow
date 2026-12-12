import type { SessionSummary } from "../api/types.gen";
import {
  highlight,
  MATCH_LIMIT,
  searchSessions,
  snippet,
  terms,
  type Part,
} from "./search";

function s(
  id: string,
  title: string,
  at: string,
  over: Partial<SessionSummary> = {},
): SessionSummary {
  return {
    id,
    projectId: "p1",
    title,
    titlePending: false,
    provider: "claude",
    model: "m",
    mode: "auto",
    status: "idle",
    unseen: false,
    repos: [],
    branch: `flow/${id}`,
    backgroundTasks: 0,
    lastActivityAt: at,
    createdAt: at,
    ...over,
  };
}

const names: Record<string, string> = { p1: "riptide", p2: "harbor" };
const projectName = (id: string) => names[id] ?? "";
const ids = (q: string, list: SessionSummary[]) =>
  searchSessions(list, projectName, q).items.map((r) => r.session.id);

// show writes parts as text, hits in brackets, parts split by "|".
const show = (parts: Part[] | undefined) =>
  parts?.map((p) => (p.hit ? `[${p.text}]` : p.text)).join("|");

describe("terms and highlight", () => {
  it("splits on whitespace, lowercased", () => {
    expect(terms("  Fix   the\tBUG ")).toEqual(["fix", "the", "bug"]);
  });

  it("marks every occurrence, case-insensitive, terms taken literally", () => {
    expect(show(highlight("Test the test", ["test"]))).toBe(
      "[Test]| the |[test]",
    );
    expect(show(highlight("a.b axb", ["a.b"]))).toBe("[a.b]| axb");
  });

  it("marks a term with an emoji and ends (no endless loop in a surrogate pair)", () => {
    expect(show(highlight("a😀😀😀b", ["😀😀"]))).toBe("a|[😀😀😀]|b");
  });
});

describe("searchSessions", () => {
  const list = [
    s("a", "Old title match", "2026-11-20T10:00:00Z"),
    s("b", "New title match", "2026-11-26T10:00:00Z"),
    s("c", "Something else", "2026-11-27T10:00:00Z", {
      branch: "fix/match-branch",
    }),
    s("d", "Unrelated", "2026-11-25T10:00:00Z", { projectId: "p2" }),
    s("k", "Kid match", "2026-11-28T10:00:00Z", { parentId: "a" }),
  ];

  it("puts title matches first, then by recency, no started sessions", () => {
    expect(ids("MATCH", list)).toEqual(["b", "a", "c"]);
  });

  it("needs every term, in any field", () => {
    expect(ids("harbor unrelated", list)).toEqual(["d"]);
    expect(ids("harbor match", list)).toEqual([]);
  });

  it("finds a session by a term only in its recap, with the snippet", () => {
    const r = searchSessions(
      [
        s("r", "Session tiles", "2026-11-27T10:00:00Z", {
          recap: "The rail tile shows the model.",
        }),
      ],
      projectName,
      "rail",
    ).items[0];
    expect(show(r.recap)).toBe("The |[rail]| tile shows the model.");
  });

  it("caps the listed matches and counts them all", () => {
    const many = Array.from({ length: MATCH_LIMIT + 5 }, (_, i) =>
      s(`m${i}`, "same", "2026-11-01T00:00:00Z"),
    );
    const out = searchSessions(many, projectName, "same");
    expect(out.items).toHaveLength(MATCH_LIMIT);
    expect(out.total).toBe(MATCH_LIMIT + 5);
  });
});

describe("snippet", () => {
  const greek =
    "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau upsilon";

  it("cuts both sides at word boundaries, undefined without a hit", () => {
    expect(show(snippet(greek, ["kappa"], 40))).toBe(
      "… theta iota |[kappa]| lambda mu nu xi …",
    );
    expect(snippet(greek, ["nothing"])).toBeUndefined();
  });
});
