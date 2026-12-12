import { act, renderHook } from "@testing-library/react";

import type { SessionStatus } from "../api/types.gen";
import { attentionCount, ICON, useAttentionBadge } from "./useAttentionBadge";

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
        s("working"),
      ]),
    ).toBe(5);
  });

  it("counts a main session once, for itself or a child that waits", () => {
    expect(
      attentionCount([
        { ...s("question"), id: "asks" },
        { ...s("approval", true), id: "k1", parentId: "asks" },
        { ...s("idle" as SessionStatus), id: "asked" },
        { ...s("plan", true), id: "k2", parentId: "asked" },
      ]),
    ).toBe(2);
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
});
