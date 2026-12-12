import { act, renderHook } from "@testing-library/react";

import type { SessionStatus } from "../api/types.gen";
import {
  attentionCount,
  badgeLabel,
  drawBadge,
  ICON,
  useAttentionBadge,
} from "./useAttentionBadge";

const s = (status: SessionStatus, unseen = false) => ({
  id: "s",
  status,
  unseen,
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
        s("failed"),
        s("working"),
        s("queued"),
        s("idle" as SessionStatus),
      ]),
    ).toBe(5);
  });

  it("counts a main session once, for itself or a child that waits", () => {
    const main = (id: string, status: SessionStatus) => ({ ...s(status), id });
    const kid = (parentId: string, status: SessionStatus) => ({
      ...s(status, true),
      id: `${parentId}-${status}`,
      parentId,
    });
    expect(
      attentionCount([
        main("asks", "question"),
        kid("asks", "approval"),
        main("asked", "idle"),
        kid("asked", "approval"),
        kid("asked", "plan"),
        main("quiet", "idle"),
        kid("quiet", "done"),
        kid("quiet", "failed"),
        kid("quiet", "working"),
        kid("gone", "question"),
      ]),
    ).toBe(2);
  });

  it("labels above 9 as 9+", () => {
    expect(badgeLabel(1)).toBe("1");
    expect(badgeLabel(9)).toBe("9");
    expect(badgeLabel(10)).toBe("9+");
  });
});

describe("drawBadge", () => {
  it("is null without a 2D canvas", () => {
    vi.mocked(HTMLCanvasElement.prototype.getContext).mockReturnValue(null);
    expect(drawBadge(new FakeImage() as HTMLImageElement, "1")).toBeNull();
  });
});

describe("useAttentionBadge", () => {
  it("puts the count in the title and the favicon, and restores both", async () => {
    const { rerender, unmount } = renderHook(
      ({ list }) => useAttentionBadge(list),
      { initialProps: { list: [s("approval"), s("done", true), s("done")] } },
    );
    expect(document.title).toBe("(2) Flow");
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,2");
    expect(link.getAttribute("type")).toBe("image/png");

    rerender({ list: Array.from({ length: 12 }, () => s("question")) });
    expect(document.title).toBe("(12) Flow");
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,9+");

    rerender({ list: [s("done")] });
    expect(document.title).toBe("Flow");
    expect(link.getAttribute("href")).toBe(ICON);
    expect(link.getAttribute("type")).toBe("image/svg+xml");

    rerender({ list: [s("plan")] });
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,1");
    unmount();
    expect(document.title).toBe("Flow");
    expect(link.getAttribute("href")).toBe(ICON);
  });

  it("leaves the icon alone when unmounted before it loaded, or without a canvas", async () => {
    link.removeAttribute("type");
    const { unmount } = renderHook(() => useAttentionBadge([s("plan")]));
    unmount();
    await act(async () => {});
    expect(link.getAttribute("href")).toBe(ICON);
    expect(link.hasAttribute("type")).toBe(false);

    vi.mocked(HTMLCanvasElement.prototype.getContext).mockReturnValue(null);
    renderHook(() => useAttentionBadge([s("plan")]));
    await act(async () => {});
    expect(link.getAttribute("href")).toBe(ICON);
  });

  it("counts each open network question with the sessions", async () => {
    const { rerender } = renderHook(
      ({ list, asks }) => useAttentionBadge(list, asks),
      { initialProps: { list: [s("done")], asks: 2 } },
    );
    expect(document.title).toBe("(2) Flow");
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,2");

    rerender({ list: [s("approval"), s("done", true)], asks: 1 });
    expect(document.title).toBe("(3) Flow");
    await act(async () => {});
    expect(link.getAttribute("href")).toBe("data:image/png;base64,3");

    rerender({ list: [s("done")], asks: 0 });
    expect(document.title).toBe("Flow");
    expect(link.getAttribute("href")).toBe(ICON);
  });

  it("does without an icon link", () => {
    link.remove();
    renderHook(() => useAttentionBadge([s("plan")]));
    expect(document.title).toBe("(1) Flow");
  });
});
