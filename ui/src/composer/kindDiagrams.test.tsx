import { fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import {
  KIND_NODES,
  KIND_TABS,
  KindDiagram,
  type KindTab,
} from "./kindDiagrams";

const en = resources.en.composer;

const titles: Record<KindTab, string> = {
  order: en.kindDiaOrderTitle,
  spec: en.kindDiaSpecTitle,
  orch: en.kindDiaOrchTitle,
};

const counts: Record<KindTab, number> = { order: 8, spec: 5, orch: 10 };

describe("KindDiagram", () => {
  it.each(KIND_TABS)("%s renders its boxes in a named group", (tab) => {
    render(
      <KindDiagram
        tab={tab}
        selected={null}
        onSelect={() => {}}
        detailId="detail"
      />,
    );
    const group = screen.getByRole("group", {
      name: new RegExp(`^${titles[tab]}`),
    });
    const boxes = within(group).getAllByRole("button");
    expect(boxes).toHaveLength(counts[tab]);
    expect(KIND_NODES[tab]).toHaveLength(counts[tab]);
    expect(boxes.map((b) => b.getAttribute("data-node")).sort()).toEqual(
      [...KIND_NODES[tab]].sort(),
    );
    for (const b of boxes) {
      expect(b).toHaveAttribute("aria-controls", "detail");
      expect(b).toHaveAttribute("aria-pressed", "false");
    }
  });

  it("selects a box on click, Enter and Space", () => {
    const onSelect = vi.fn();
    render(
      <KindDiagram
        tab="orch"
        selected={null}
        onSelect={onSelect}
        detailId="detail"
      />,
    );
    const review = screen.getByRole("button", {
      name: `${en.kindDiaOrchReview}, ${resources.en.course.station.inspection}`,
    });
    fireEvent.click(review);
    expect(onSelect).toHaveBeenLastCalledWith("review");
    fireEvent.keyDown(review, { key: "Enter" });
    expect(onSelect).toHaveBeenLastCalledWith("review");
    const space = fireEvent.keyDown(review, { key: " " });
    expect(space).toBe(false);
    expect(onSelect).toHaveBeenLastCalledWith("review");
    expect(onSelect).toHaveBeenCalledTimes(3);
    fireEvent.keyDown(review, { key: "a" });
    expect(onSelect).toHaveBeenCalledTimes(3);
  });

  it("presses exactly the selected box", () => {
    render(
      <KindDiagram
        tab="spec"
        selected="plan"
        onSelect={() => {}}
        detailId="detail"
      />,
    );
    const pressed = screen
      .getAllByRole("button")
      .filter((b) => b.getAttribute("aria-pressed") === "true");
    expect(pressed).toHaveLength(1);
    expect(pressed[0]).toHaveAttribute("data-node", "plan");
  });

  it("keeps ids unique across instances", () => {
    const { container } = render(
      <>
        <KindDiagram
          tab="order"
          selected={null}
          onSelect={() => {}}
          detailId="a"
        />
        <KindDiagram
          tab="order"
          selected={null}
          onSelect={() => {}}
          detailId="b"
        />
      </>,
    );
    const ids = [...container.querySelectorAll("[id]")].map((e) => e.id);
    expect(ids.length).toBeGreaterThan(0);
    expect(new Set(ids).size).toBe(ids.length);
    for (const svg of container.querySelectorAll("svg")) {
      for (const ref of svg.getAttribute("aria-labelledby")!.split(" ")) {
        expect(svg.querySelector(`[id="${ref}"]`)).not.toBeNull();
      }
    }
    for (const line of container.querySelectorAll("[marker-end]")) {
      const ref = line.getAttribute("marker-end")!.slice(5, -1);
      expect(
        line.closest("svg")!.querySelector(`[id="${ref}"]`),
      ).not.toBeNull();
    }
  });
});
