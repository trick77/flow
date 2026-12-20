import { render } from "@testing-library/react";

import "../i18n";
import { Markdown } from "./Markdown";
import { planChanges } from "./planChanges";

const lines = (before: string, after: string) => [
  ...planChanges(before, after).lines,
];

describe("planChanges", () => {
  it("names the lines that are new or reworded, not the ones that moved down", () => {
    const before = "# Plan\n\nOne.\n\n- a\n- b";
    const after = "# Plan\n\nZero.\n\nOne.\n\n- a\n- b, twice";
    expect(lines(before, after)).toEqual([3, 8]);
    expect(planChanges(before, after).removed).toBe(true);
  });

  it("takes neither an indent nor a renumbered item for a change", () => {
    expect(planChanges("1. a\n2. b", "0. new\n1. a\n   2.  b")).toEqual({
      lines: new Set([1]),
      removed: false,
    });
  });

  it("says a passage only went", () => {
    expect(planChanges("a\n\nb\n\nc", "a\n\nc")).toEqual({
      lines: new Set(),
      removed: true,
    });
  });

  it("finds nothing between two equal texts", () => {
    expect(planChanges("a\n\nb", "a\n\n\nb\n")).toEqual({
      lines: new Set(),
      removed: false,
    });
  });
});

describe("a plan's changed passages", () => {
  const show = (before: string, after: string) => {
    const { container } = render(
      <Markdown
        text={after}
        criteria
        changed={planChanges(before, after).lines}
      />,
    );
    return [...container.querySelectorAll(".chg")];
  };

  it("marks neighbouring blocks as one, a list by its items", () => {
    const marked = show(
      "# Plan\n\n- a\n- b\n\nEnd.",
      "# Plan\n\nNew.\n\nToo.\n\n- a\n- c\n\nEnd.",
    );
    expect(marked.map((e) => [e.tagName, e.textContent?.trim()])).toEqual([
      ["DIV", "New.Too."],
      ["LI", "c"],
    ]);
  });

  it("marks a nested item alone, not the one around it", () => {
    const marked = show("- a\n  - x\n  - y", "- a\n  - x\n  - z");
    expect(marked.map((e) => e.textContent?.trim())).toEqual(["z"]);
  });

  it("keeps a criterion's row and a task's checkbox", () => {
    const head = "## Acceptance criteria\n\n";
    const [row] = show(
      `${head}- AC-1: One.\n- AC-2: Two.`,
      `${head}- AC-1: One.\n- AC-2: Three.`,
    );
    expect(row).toHaveClass("ac-item", "chg");
    const [task] = show("- [ ] a\n- [ ] b", "- [ ] a\n- [x] b");
    expect(task).toHaveClass("task-list-item", "chg");
    expect(task.querySelector("input")).toHaveAttribute(
      "aria-labelledby",
      task.id,
    );
  });
});
