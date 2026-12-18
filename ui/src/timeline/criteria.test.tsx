import { render } from "@testing-library/react";

import { Markdown } from "./Markdown";

function html(text: string, criteria = true): HTMLElement {
  return render(<Markdown text={text} criteria={criteria} />).container;
}

// rows lists the criteria as rendered: "id | text | check" each, the check
// empty without one.
function rows(el: HTMLElement): string[] {
  return [...el.querySelectorAll("li.ac-item")].map((li) => {
    const id = li.querySelector(":scope > .ac-id")?.textContent;
    const txt = li.querySelector(":scope > .ac-txt");
    const check = txt?.querySelector(":scope > .ac-check > .ac-check-t");
    const body = [...(txt?.childNodes ?? [])]
      .filter((n) => !(n instanceof Element && n.matches(".ac-check")))
      .map((n) => n.textContent)
      .join("");
    return `${id} | ${body} | ${check?.textContent ?? ""}`;
  });
}

const PLAN = [
  "## Context",
  "",
  "- covers AC-2 as well",
  "",
  "## Acceptance criteria",
  "",
  "- AC-1: Merge is refused with a hint on `make hooks` (check: Go-Test im course/host-Paket; manuell).",
  "- AC-2: The gate stays off (check: Go-Test gateStep).",
  "",
  "## Risks",
  "",
  "- AC-3 depends on the sidecar",
].join("\n");

describe("acceptance criteria in a plan", () => {
  it("shows the section's criteria as rows: badge, text, check", () => {
    const el = html(PLAN);
    expect(rows(el)).toEqual([
      "AC-1 | Merge is refused with a hint on make hooks. | Go-Test im course/host-Paket; manuell",
      "AC-2 | The gate stays off. | Go-Test gateStep",
    ]);
    const list = el.querySelector("li.ac-item")?.parentElement;
    expect(list).toHaveClass("ac-list");
    expect(el.querySelector(".ac-txt code")?.textContent).toBe("make hooks");
    expect(el.querySelector(".ac-check-k")?.textContent).toBe("Check");
  });

  it("leaves an AC-n anywhere else as written", () => {
    const el = html(PLAN);
    const plain = [...el.querySelectorAll("li:not(.ac-item)")].map(
      (li) => li.textContent,
    );
    expect(plain).toEqual([
      "covers AC-2 as well",
      "AC-3 depends on the sidecar",
    ]);
  });

  it("leaves an answer's text alone without criteria", () => {
    const el = html(PLAN, false);
    expect(el.querySelector(".ac-item, .ac-id, .ac-check")).toBeNull();
    expect(el.querySelectorAll("li")[1].textContent).toBe(
      "AC-1: Merge is refused with a hint on make hooks (check: Go-Test im course/host-Paket; manuell).",
    );
  });

  it.each([
    ["a heading of another level", "### Acceptance Criteria\n\n- AC-1: x"],
    ["a numbered list", "## Acceptance criteria\n\n1. AC-1: x"],
    ["a strong id", "## Acceptance criteria\n\n- **AC-1**: x"],
    ["a strong id with its colon", "## Acceptance criteria\n\n- **AC-1:** x"],
    ["an id as code", "## Acceptance criteria\n\n- `AC-1` — x"],
    ["a dot after the id", "## Acceptance criteria\n\n- AC-1. x"],
  ])("reads %s", (_, text) => {
    expect(rows(html(text))).toEqual(["AC-1 | x | "]);
  });

  it.each([
    ["an id not at the start", "## Acceptance criteria\n\n- Covers AC-1: x"],
    ["a line without a list mark", "## Acceptance criteria\n\nAC-1: x"],
    ["a nested list", "## Acceptance criteria\n\n- Group\n  - AC-1: x"],
    ["a code block", "## Acceptance criteria\n\n```\n- AC-1: x\n```"],
    ["a plan without the heading", "## Criteria\n\n- AC-1: x"],
    [
      "a section after the heading's",
      "## Acceptance criteria\n\nNone.\n\n## Later\n\n- AC-1: x",
    ],
    ["an id run on", "## Acceptance criteria\n\n- AC-1x: x"],
  ])("passes over %s", (_, text) => {
    expect(html(text).querySelector(".ac-item")).toBeNull();
  });

  it("ends the section at the next heading of its level, not a deeper one", () => {
    const el = html(
      "# Plan\n\n## Acceptance criteria\n\n- AC-1: a\n\n### Later ones\n\n- AC-2: b\n\n## Risks\n\n- AC-3: c",
    );
    expect(rows(el).map((r) => r.split(" | ")[0])).toEqual(["AC-1", "AC-2"]);
  });

  it("reads only the first section with criteria", () => {
    const el = html(
      "## Acceptance criteria\n\n- AC-1: a\n\n## Acceptance criteria, revised\n\n- AC-2: b",
    );
    expect(rows(el).map((r) => r.split(" | ")[0])).toEqual(["AC-1"]);
  });

  it("keeps the bullets of a mixed list's other items", () => {
    const el = html("## Acceptance criteria\n\n- AC-1: a\n- Note: b");
    expect(el.querySelector("ul")).not.toHaveClass("ac-list");
    expect(el.querySelectorAll("li.ac-item")).toHaveLength(1);
    expect(el.querySelectorAll("li:not(.ac-item)")).toHaveLength(1);
  });

  it.each([
    [
      "code in the check",
      "- AC-1: a (check: `go test ./x/`).",
      "AC-1 | a. | go test ./x/",
    ],
    [
      "brackets in the check",
      "- AC-1: a (check: Test (manuell)).",
      "AC-1 | a. | Test (manuell)",
    ],
    ["no period", "- AC-1: a (check: T)", "AC-1 | a | T"],
    ["a semicolon", "- AC-1: a (check: T);", "AC-1 | a; | T"],
    [
      "code right before the check",
      "- AC-1: runs `x` (check: T).",
      "AC-1 | runs x. | T",
    ],
    [
      "two checks, the last taken",
      "- AC-1: a (check: T) b (check: U).",
      "AC-1 | a (check: T) b. | U",
    ],
    [
      "a check in a code span",
      "- AC-1: a `(check: T)`.",
      "AC-1 | a (check: T). | ",
    ],
    [
      "a check mid-sentence",
      "- AC-1: a (check: T) and more.",
      "AC-1 | a (check: T) and more. | ",
    ],
    [
      "an unbalanced check",
      "- AC-1: a (check: T (open.",
      "AC-1 | a (check: T (open. | ",
    ],
    ["an empty check", "- AC-1: a (check: ).", "AC-1 | a (check: ). | "],
    ["a bracket closing in code", "- AC-1: a (check: `f)`).", "AC-1 | a. | f)"],
  ])("splits the check off: %s", (_, item, want) => {
    expect(rows(html(`## Acceptance criteria\n\n${item}`))).toEqual([want]);
  });

  it("leaves a task list item as written, its checkbox kept", () => {
    const el = html("## Acceptance criteria\n\n- [ ] AC-1: a\n- AC-2: b");
    expect(rows(el)).toEqual(["AC-2 | b | "]);
    expect(el.querySelector("li.task-list-item input")).not.toBeNull();
  });

  it("shows a repeated number once, as the check reads it", () => {
    const el = html("## Acceptance criteria\n\n- AC-1: a\n- AC-1: b");
    expect(rows(el)).toEqual(["AC-1 | a | "]);
    expect(el.querySelectorAll("li")[1].textContent).toBe("AC-1: b");
  });

  it("takes the section the check reads, criteria without list marks too", () => {
    const el = html(
      "## Acceptance criteria\n\nAC-1: a\n\n## Acceptance criteria, revised\n\n- AC-2: b",
    );
    expect(el.querySelector(".ac-item")).toBeNull();
  });
});
