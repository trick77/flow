import type { SessionSummary } from "../api/types.gen";
import {
  contains,
  highlight,
  MATCH_LIMIT,
  RECENT_LIMIT,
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

describe("terms", () => {
  it("splits on whitespace, lowercases and drops empties", () => {
    expect(terms("  Fix   the\tBUG ")).toEqual(["fix", "the", "bug"]);
    expect(terms("   ")).toEqual([]);
  });
});

describe("highlight", () => {
  it("marks every occurrence, case-insensitive", () => {
    expect(highlight("Test the test", ["test"])).toEqual([
      { text: "Test", hit: true },
      { text: " the ", hit: false },
      { text: "test", hit: true },
    ]);
  });

  it("merges overlapping and adjacent hits", () => {
    expect(highlight("abcd", ["abc", "bcd"])).toEqual([
      { text: "abcd", hit: true },
    ]);
    expect(highlight("aaa", ["aa"])).toEqual([{ text: "aaa", hit: true }]);
  });

  it("gives one plain part without terms and none for empty text", () => {
    expect(highlight("plain", [])).toEqual([{ text: "plain", hit: false }]);
    expect(highlight("", ["x"])).toEqual([]);
  });

  it("marks the original characters where lowercasing changes the length", () => {
    expect(highlight("İstanbul fix", ["fix"])).toEqual([
      { text: "İstanbul ", hit: false },
      { text: "fix", hit: true },
    ]);
  });

  it("marks a term with an emoji and ends (no endless loop in a surrogate pair)", () => {
    expect(highlight("fix 😀 bug 😀😀", ["😀"])).toEqual([
      { text: "fix ", hit: false },
      { text: "😀", hit: true },
      { text: " bug ", hit: false },
      { text: "😀😀", hit: true },
    ]);
    expect(highlight("a😀😀😀b", ["😀😀"])).toEqual([
      { text: "a", hit: false },
      { text: "😀😀😀", hit: true },
      { text: "b", hit: false },
    ]);
  });

  it("takes terms literally, not as patterns", () => {
    expect(highlight("a.b axb", ["a.b"])).toEqual([
      { text: "a.b", hit: true },
      { text: " axb", hit: false },
    ]);
    expect(contains("cost (usd)", "(usd)")).toBe(true);
    expect(contains("axb", "a.b")).toBe(false);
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
  ];

  it("lists no session another one started", () => {
    const kid = s("k", "Kid match", "2026-11-28T10:00:00Z", { parentId: "a" });
    expect(ids("match", [...list, kid])).toEqual(ids("match", list));
    expect(ids("", [...list, kid])).toEqual(ids("", list));
  });

  it("lists the most recent sessions for an empty query", () => {
    const many = Array.from({ length: RECENT_LIMIT + 3 }, (_, i) =>
      s(
        `x${i}`,
        `t${i}`,
        `2026-11-${String(10 + i).padStart(2, "0")}T00:00:00Z`,
      ),
    );
    const out = searchSessions(many, projectName, "  ");
    expect(out.items).toHaveLength(RECENT_LIMIT);
    expect(out.total).toBe(RECENT_LIMIT);
    expect(out.items[0].session.id).toBe(`x${RECENT_LIMIT + 2}`);
    expect(out.items[0].title).toEqual([
      { text: out.items[0].session.title, hit: false },
    ]);
  });

  it("puts title matches first, then by recency", () => {
    const out = searchSessions(list, projectName, "MATCH").items;
    expect(out.map((r) => r.session.id)).toEqual(["b", "a", "c"]);
    expect(out[2].branch).toEqual([
      { text: "fix/", hit: false },
      { text: "match", hit: true },
      { text: "-branch", hit: false },
    ]);
  });

  it("shows a branch without Flow's prefix and still matches the full name", () => {
    const list2 = [
      s("one", "x", "2026-11-27T00:00:00Z", { branch: "flow/baue-shipo" }),
      s("two", "y", "2026-11-26T00:00:00Z", { branch: "main" }),
    ];
    const [one] = searchSessions(list2, projectName, "flow/baue").items;
    expect(one.session.id).toBe("one");
    expect(one.branch).toEqual([{ text: "baue-shipo", hit: false }]);
    const [hit] = searchSessions(list2, projectName, "shipo").items;
    expect(hit.branch).toEqual([
      { text: "baue-", hit: false },
      { text: "shipo", hit: true },
    ]);
    const [plain] = searchSessions(list2, projectName, "main").items;
    expect(plain.branch).toEqual([{ text: "main", hit: true }]);
  });

  it("ranks more terms in the title higher", () => {
    expect(
      ids("fix login", [
        s("one", "fix", "2026-11-27T00:00:00Z", { branch: "flow/login" }),
        s("two", "fix login", "2026-11-01T00:00:00Z"),
      ]),
    ).toEqual(["two", "one"]);
  });

  it("needs every term, in any field", () => {
    expect(ids("harbor unrelated", list)).toEqual(["d"]);
    expect(ids("harbor match", list)).toEqual([]);
    const d = searchSessions(list, projectName, "harbor").items[0];
    expect(d.project).toEqual([{ text: "harbor", hit: true }]);
  });

  it("still finds a pending title by its first line, after shown matches", () => {
    const list = [
      s("pend", "fix the parser", "2026-11-28T10:00:00Z", {
        titlePending: true,
      }),
      s("shown", "parser docs", "2026-11-27T10:00:00Z"),
    ];
    expect(ids("parser", list)).toEqual(["shown", "pend"]);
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

// show writes parts as text, hits in brackets, parts split by "|".
const show = (parts: Part[] | undefined) =>
  parts?.map((p) => (p.hit ? `[${p.text}]` : p.text)).join("|");

describe("snippet", () => {
  const greek =
    "alpha beta gamma delta epsilon zeta eta theta iota kappa lambda mu nu xi omicron pi rho sigma tau upsilon";

  it("starts at the text's start without a leading ellipsis", () => {
    expect(show(snippet(greek, ["alpha"], 40))).toBe(
      "[alpha]| beta gamma delta epsilon zeta eta …",
    );
  });

  it("cuts both sides at word boundaries in the middle", () => {
    expect(show(snippet(greek, ["kappa"], 40))).toBe(
      "… theta iota |[kappa]| lambda mu nu xi …",
    );
  });

  it("keeps a hit at the text's end in the window's first third", () => {
    // Not more of what comes before: a line that cuts its end would hide
    // the hit.
    expect(show(snippet(greek, ["upsilon"], 40))).toBe(
      "… sigma tau |[upsilon]",
    );
  });

  it("centres on the first word that occurs, in their order, marking all", () => {
    expect(show(snippet(greek, ["lambda", "iota"], 40))).toBe(
      "… |[iota]| kappa |[lambda]| mu nu xi omicron pi …",
    );
    expect(show(snippet(greek, ["iota", "lambda"], 40))).toBe(
      "… eta theta |[iota]| kappa |[lambda]| mu nu xi …",
    );
    // A word that does not occur gives way to the next.
    expect(show(snippet(greek, ["nothing", "iota"], 40))).toBe(
      "… eta theta |[iota]| kappa lambda mu nu xi …",
    );
  });

  it("is the whole text when it fits, and undefined without a hit", () => {
    expect(show(snippet("short text here", ["text"]))).toBe(
      "short |[text]| here",
    );
    expect(snippet(greek, ["nothing"])).toBeUndefined();
    expect(snippet("", ["a"])).toBeUndefined();
  });

  it("keeps an ellipsis apart from a hit at the window's edge", () => {
    expect(snippet("one two three four five", ["three"], 7)).toEqual([
      { text: "… ", hit: false },
      { text: "three", hit: true },
      { text: " …", hit: false },
    ]);
  });

  it("shows a hit longer than the window whole", () => {
    expect(show(snippet("aa verylongword bb", ["verylongword"], 4))).toBe(
      "… |[verylongword]| …",
    );
  });

  it("cuts a word without spaces where it is", () => {
    const long = "x".repeat(60) + "HIT" + "y".repeat(60);
    expect(show(snippet(long, ["hit"], 30))).toBe(
      `… ${"x".repeat(10)}|[HIT]|${"y".repeat(17)} …`,
    );
  });

  it("cuts multi-byte text at characters, never inside a surrogate pair", () => {
    expect(
      show(snippet("Zürich straße café über alles naïve", ["CAFÉ"], 20)),
    ).toBe("… |[café]| über …");
    const e = "😀".repeat(20) + "X" + "😀".repeat(20);
    expect(show(snippet(e, ["x"], 21))).toBe(
      `… ${"😀".repeat(3)}|[X]|${"😀".repeat(6)} …`,
    );
    expect(show(snippet(e, ["x"], 20))).toBe(
      `… ${"😀".repeat(3)}|[X]|${"😀".repeat(6)} …`,
    );
  });
});

describe("searchSessions with recaps", () => {
  const list = [
    s("t", "Effort in the model picker", "2026-11-20T10:00:00Z"),
    s("r", "Session tiles", "2026-11-27T10:00:00Z", {
      recap: "The rail tile shows the model but drops the effort level.",
    }),
    s("both", "Effort labels", "2026-11-10T10:00:00Z", {
      recap: "Not yet shown in the rail.",
    }),
    s("plain", "Unrelated", "2026-11-26T10:00:00Z"),
  ];

  it("finds a session by a term only in its recap, with the snippet", () => {
    const out = searchSessions(list, projectName, "rail");
    expect(out.items.map((r) => r.session.id)).toEqual(["r", "both"]);
    expect(out.items[0].recap).toEqual([
      { text: "The ", hit: false },
      { text: "rail", hit: true },
      {
        text: " tile shows the model but drops the effort level.",
        hit: false,
      },
    ]);
    expect(out.items[0].title).toEqual([{ text: "Session tiles", hit: false }]);
  });

  it("matches terms spread over title and recap", () => {
    expect(ids("labels rail", list)).toEqual(["both"]);
    expect(ids("labels nowhere", list)).toEqual([]);
  });

  it("ranks title matches first, then those that need no recap", () => {
    // "effort": t and both in the title, r only in its recap.
    expect(ids("effort", list)).toEqual(["t", "both", "r"]);
    // "model": t has it in the title, r only in its recap.
    expect(ids("model", list)).toEqual(["t", "r"]);
    // Equal title count: the one that matches without its recap (here by
    // its branch) first, though the other is more recent.
    const tie = [
      s("new", "Tiles", "2026-11-27T10:00:00Z", { recap: "about harbor" }),
      s("old", "Tiles", "2026-11-01T10:00:00Z", { branch: "harbor-fix" }),
    ];
    expect(ids("tiles harbor", tie)).toEqual(["old", "new"]);
  });

  it("carries a recap only when a term hits it", () => {
    const out = searchSessions(list, projectName, "effort");
    const byId = new Map(out.items.map((r) => [r.session.id, r]));
    expect(byId.get("t")).not.toHaveProperty("recap");
    expect(byId.get("both")).not.toHaveProperty("recap");
    expect(show(byId.get("r")!.recap)).toBe(
      "The rail tile shows the model but drops the |[effort]| level.",
    );
  });

  it("centres the snippet on the term the row does not show", () => {
    const one = [
      s("e", "Effort in the picker", "2026-11-27T10:00:00Z", {
        recap:
          "Effort moved into the model picker; the composer bar lost its control. Open: the rail does not show the level yet.",
      }),
    ];
    // "effort" is in the title, "rail" only in the recap: the line shows
    // "rail", though "effort" comes first in the query and the text.
    const r = searchSessions(one, projectName, "effort rail", 40).items[0];
    expect(show(r.recap)).toBe("… Open: the |[rail]| does not show the …");
  });

  it("cuts the recap snippet to the width asked", () => {
    const r = searchSessions(list, projectName, "drops", 20).items[0];
    expect(show(r.recap)).toBe("… but |[drops]| the …");
  });

  it("lists recent sessions without recaps for an empty query", () => {
    const out = searchSessions(list, projectName, " ");
    expect(out.items).toHaveLength(4);
    for (const r of out.items) expect(r).not.toHaveProperty("recap");
  });
});
