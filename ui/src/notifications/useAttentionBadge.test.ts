import { act, renderHook } from "@testing-library/react";

import type { Course, SessionStatus, SessionSummary } from "../api/types.gen";
import { layoutByStatus } from "../sidebar/group";
import { attentionCount, ICON, useAttentionBadge } from "./useAttentionBadge";

let ids = 0;
const s = (
  status: SessionStatus,
  unseen = false,
  extra: Partial<SessionSummary> = {},
): SessionSummary => ({
  id: `s${++ids}`,
  projectId: "p",
  title: "t",
  titlePending: false,
  provider: "claude",
  model: "m",
  mode: "auto",
  status,
  unseen,
  repos: [],
  branch: "b",
  backgroundTasks: 0,
  lastActivityAt: "2026-12-16T08:00:00Z",
  createdAt: "2026-12-16T08:00:00Z",
  ...extra,
});

// FakeImage loads at once: jsdom loads no images.
class FakeImage {
  onload: (() => void) | null = null;
  set src(_url: string) {
    queueMicrotask(() => this.onload?.());
  }
}

let link: HTMLLinkElement;
const drawn: string[] = [];

beforeEach(() => {
  link = document.createElement("link");
  link.rel = "icon";
  link.type = "image/svg+xml";
  link.setAttribute("href", ICON);
  document.head.append(link);
  document.title = "Flow";
  drawn.length = 0;
  vi.stubGlobal("Image", FakeImage);
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    () =>
      ({
        drawImage: vi.fn(),
        beginPath: vi.fn(),
        arc: vi.fn(),
        fill: vi.fn(),
        stroke: vi.fn(),
        fillText: (text: string) => drawn.push(text),
      }) as unknown as CanvasRenderingContext2D,
  );
  vi.spyOn(HTMLCanvasElement.prototype, "toDataURL").mockImplementation(
    () => `data:image/png;base64,${drawn[drawn.length - 1]}`,
  );
});

afterEach(() => {
  link.remove();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("attentionCount", () => {
  it("counts sessions needing the owner and unseen finished ones", () => {
    expect(
      attentionCount([
        s("approval"),
        s("question"),
        s("plan"),
        s("done", true),
        s("failed", true),
        s("done"),
        s("working"),
      ]),
    ).toBe(5);
  });

  it("counts a main session once, for itself or a child that waits", () => {
    expect(
      attentionCount([
        s("question", false, { id: "asks" }),
        s("approval", true, { id: "k1", parentId: "asks" }),
        s("idle", false, { id: "asked" }),
        s("plan", true, { id: "k2", parentId: "asked" }),
      ]),
    ).toBe(2);
  });

  it("counts exactly the rows Needs you shows: a steered course that waits, a spec with its build", () => {
    const refused: Course = {
      steps: [
        { id: "units", state: "done", round: 1 },
        { id: "merge", state: "refused", round: 1 },
      ],
    };
    const list = [
      // No status asks: the course waits on the owner.
      s("idle", false, { id: "waits", course: refused }),
      // A spec under its build asks: one row, the build's.
      s("idle", false, { id: "build" }),
      s("question", false, { id: "spec", kind: "spec", revisionOf: "build" }),
      s("approval", false, { id: "own" }),
      s("working", false, { id: "busy" }),
      s("idle", false, { id: "quiet" }),
    ];
    const needs = layoutByStatus(list).sections.needs.map((r) => r.session.id);
    expect(needs.sort()).toEqual(["build", "own", "waits"]);
    expect(attentionCount(list)).toBe(needs.length);
  });

  describe("a pull request open on GitHub", () => {
    const openPulls = [{ repo: "o/a", number: 7 }];
    const stopped: Course = {
      steps: [
        { id: "units", state: "done", round: 1 },
        { id: "gate", state: "done", round: 1 },
        { id: "merge", state: "pending", round: 1 },
      ],
    };

    it("is not counted on the shelf, counted off it", () => {
      const shelved = s("idle", false, { course: stopped, settled: true });
      expect(layoutByStatus([shelved]).settled).toHaveLength(1);
      expect(attentionCount([shelved])).toBe(0);
      // Stopped before its merge alone is no wait.
      const rest = s("done", false, { course: stopped });
      expect(attentionCount([rest])).toBe(0);
      const open = { ...rest, openPulls };
      expect(attentionCount([open])).toBe(1);
      // Pinned, it still waits.
      expect(attentionCount([{ ...open, pinned: true }])).toBe(1);
    });

    it("counts what Needs you shows in a mixed list, the shelf left out", () => {
      const list = [
        s("idle", false, { id: "shelf", course: stopped, settled: true }),
        s("done", false, { id: "waits", course: stopped, openPulls }),
        s("done", false, { id: "rests", course: stopped }),
        s("approval", false, { id: "asks" }),
        s("done", false, { id: "seen", settled: true }),
        s("working", false, { id: "busy" }),
      ];
      const needs = layoutByStatus(list).sections.needs.map(
        (r) => r.session.id,
      );
      expect(needs.sort()).toEqual(["asks", "waits"]);
      expect(attentionCount(list)).toBe(needs.length);
    });
  });
});

describe("useAttentionBadge", () => {
  it("puts the count in the title and the favicon, and restores both", async () => {
    const { rerender, unmount } = renderHook(
      ({ list, asks }) => useAttentionBadge(list, asks),
      { initialProps: { list: [s("approval"), s("done", true)], asks: 1 } },
    );
    expect(document.title).toBe("(3) Flow");
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,3");

    rerender({ list: [s("done")], asks: 0 });
    expect(document.title).toBe("Flow");
    expect(link.getAttribute("href")).toBe(ICON);
    unmount();
    expect(document.title).toBe("Flow");
  });

  // The title of a label, an en space each side of the middot.
  const EN = String.fromCharCode(0x2002);
  const titled = (label: string) => `${label}${EN}·${EN}Flow`;
  const badge = (asks: number, label?: string) =>
    renderHook(
      (p: { asks: number; label?: string }) =>
        useAttentionBadge([], p.asks, p.label),
      { initialProps: { asks, label } },
    );

  it("names the label before the app, after the count", () => {
    const { rerender, unmount } = badge(0, "First");
    expect(document.title).toBe(titled("First"));
    rerender({ asks: 2, label: "First" });
    expect(document.title).toBe(`(2) ${titled("First")}`);
    rerender({ asks: 2, label: "Second" });
    expect(document.title).toBe(`(2) ${titled("Second")}`);
    unmount();
    expect(document.title).toBe("Flow");
  });

  it("shows a label as it is written", () => {
    badge(0, "a & b < c");
    expect(document.title).toBe(titled("a & b < c"));
  });

  it("is the app alone without a label", () => {
    const { rerender } = badge(0, "");
    expect(document.title).toBe("Flow");
    rerender({ asks: 1, label: "" });
    expect(document.title).toBe("(1) Flow");
    rerender({ asks: 0, label: "First" });
    expect(document.title).toBe(titled("First"));
    rerender({ asks: 0, label: undefined });
    expect(document.title).toBe("Flow");
  });
});
