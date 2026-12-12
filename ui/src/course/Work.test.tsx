import { fireEvent, render, screen } from "@testing-library/react";

import { ActivityFold } from "../timeline/Activity";
import type { FoldItem, TimelineItem } from "../timeline/fold";
import { stepsOf, Work } from "./Work";

const group = (key: string, tools: number, more: Partial<FoldItem> = {}) =>
  ({
    type: "fold",
    key,
    running: false,
    latest: false,
    rows: [
      ...Array.from({ length: tools }, (_, i) => ({
        type: "tool",
        key: `${key}-${i}`,
        toolId: `${key}-${i}`,
        name: "Read",
        kind: "read",
        path: `${key}${i}.go`,
        nested: false,
      })),
      { type: "thought", key: `${key}-t`, text: "hm" },
    ],
    ...more,
  }) as FoldItem;

const notice = { type: "notice", key: "n" } as unknown as TimelineItem;

const renderItem = (item: TimelineItem) =>
  item.type === "fold" ? (
    <ActivityFold key={item.key} fold={item} sessionId="s1" />
  ) : (
    <div key={item.key} data-testid={item.key} />
  );

describe("Work", () => {
  it("counts a group's tool calls and one for every other item", () => {
    expect(stepsOf([group("a", 3), notice, group("b", 0)])).toBe(4);
    expect(stepsOf([])).toBe(0);
  });

  it("opens to the rows without the group's own line", () => {
    render(<Work items={[group("a", 2), notice]} renderItem={renderItem} />);
    const line = screen.getByRole("button", { name: /^Work/ });
    expect(line).toHaveTextContent(/^Work\s·\s3 steps$/);
    expect(screen.queryByTestId("a")).toBeNull();
    fireEvent.click(line);
    expect(line).toHaveAttribute("aria-expanded", "true");
    const fold = screen.getByTestId("a");
    expect(fold.querySelector(".fold-head")).toBeNull();
    expect(screen.getByText("a0.go")).toBeInTheDocument();
    expect(screen.getByTestId("n")).toBeInTheDocument();
    fireEvent.click(line);
    expect(screen.queryByTestId("a")).toBeNull();
  });

  it("shows the running group's live line while folded", () => {
    const live = group("live", 1, { running: true, latest: true });
    render(<Work items={[notice, live]} renderItem={renderItem} live={live} />);
    expect(
      screen.getByTestId("live").querySelector(".fold-head"),
    ).not.toBeNull();
  });
});
