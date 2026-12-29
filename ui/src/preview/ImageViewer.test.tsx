import { act, fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";

import { resources } from "../i18n/resources";
import type { ViewerImage } from "./ImageViewer";
import { PreviewProvider, usePreviewSession } from "./PreviewContext";

const en = resources.en.preview;

const images: ViewerImage[] = Array.from({ length: 8 }, (_, i) => ({
  to: `/s${i + 1}.png`,
  title: `Shot ${i + 1}`,
  label: `s${i + 1}.png`,
  version: "v1",
}));

// Opener opens the viewer at start; its button can go while it is open.
function Opener({ start }: { start: number }) {
  const session = usePreviewSession();
  const [gone, setGone] = useState(false);
  return (
    <>
      <button type="button" className="pv-btn">
        Preview
      </button>
      {!gone && (
        <button
          type="button"
          onClick={(e) => session?.openViewer(images, start, e.currentTarget)}
        >
          open
        </button>
      )}
      <button type="button" onClick={() => setGone(true)}>
        drop
      </button>
    </>
  );
}

const view = ({
  start = 0,
  enabled = true,
  hidden = false,
  sessionId = "s1",
}) => (
  <PreviewProvider sessionId={sessionId} enabled={enabled}>
    <section className="session-view" hidden={hidden}>
      <Opener start={start} />
    </section>
  </PreviewProvider>
);

async function show(props: Parameters<typeof view>[0]) {
  const { rerender } = render(view(props));
  await act(async () => {});
  fireEvent.click(screen.getByRole("button", { name: "open" }));
  return async (next: Parameters<typeof view>[0]) => {
    rerender(view({ ...props, ...next }));
    await act(async () => {});
  };
}

const key = (k: string) =>
  fireEvent.keyDown(document.activeElement ?? document.body, { key: k });
const button = (name: string) => screen.getByRole("button", { name });

beforeEach(() => {
  vi.stubGlobal(
    "fetch",
    vi.fn(
      async () => new Response(JSON.stringify({ items: [] }), { status: 200 }),
    ),
  );
});
afterEach(() => vi.unstubAllGlobals());

describe("ImageViewer", () => {
  it("steps through the whole set and stops at its ends", async () => {
    await show({ start: 6 });
    const dialog = screen.getByRole("dialog", { name: /Shot 7/ });
    expect(dialog).toHaveTextContent("7 / 8");
    const behind = vi.fn();
    document.addEventListener("keydown", behind);
    button(en.viewerNext).focus();
    key("ArrowRight");
    expect(dialog).toHaveTextContent("8 / 8");
    expect(screen.getByRole("img", { name: "Shot 8" })).toHaveAttribute(
      "src",
      "/api/sessions/s1/preview-image?path=%2Fs8.png&v=v1",
    );
    expect(button(en.viewerNext)).toBeDisabled();
    // The focus left the disabled button: the keys still work.
    expect(button(en.viewerPrevious)).toHaveFocus();
    key("ArrowRight");
    expect(dialog).toHaveTextContent("8 / 8");
    key("ArrowLeft");
    document.removeEventListener("keydown", behind);
    expect(dialog).toHaveTextContent("7 / 8");
    expect(behind).not.toHaveBeenCalled();
  });

  it("gives the focus back to its opener on Escape", async () => {
    await show({});
    expect(button(en.viewerPrevious)).toBeDisabled();
    key("Escape");
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
    expect(button("open")).toHaveFocus();
  });

  it("gives the focus to the Preview button once its opener is gone", async () => {
    await show({});
    fireEvent.click(button("drop"));
    key("Escape");
    expect(button("Preview")).toHaveFocus();
  });

  it("says an image did not load and tries again, warm or paged back to", async () => {
    const update = await show({ enabled: false });
    fireEvent.error(screen.getByRole("img", { name: "Shot 1" }));
    expect(screen.getByText(en.imageFailed)).toBeInTheDocument();
    await update({ enabled: true });
    fireEvent.error(screen.getByRole("img", { name: "Shot 1" }));
    key("ArrowRight");
    key("ArrowLeft");
    expect(screen.getByRole("img", { name: "Shot 1" })).toBeInTheDocument();
  });

  it("keeps hearing keys when the placeholder goes with its focused button", async () => {
    await show({});
    fireEvent.error(screen.getByRole("img", { name: "Shot 1" }));
    screen.getAllByRole("button", { name: en.open })[1].focus();
    key("ArrowRight");
    key("ArrowRight");
    expect(screen.getByRole("dialog")).toHaveTextContent("3 / 8");
  });

  it("leaves the rest of the double click that opened it alone", async () => {
    await show({ start: 1 });
    const click = (el: Element, detail: number) => {
      fireEvent.pointerDown(el);
      fireEvent.pointerUp(el);
      fireEvent.click(el, { detail });
    };
    const dialog = screen.getByRole("dialog");
    const scrim = dialog.parentElement as HTMLElement;
    for (const at of [scrim, button(en.viewerClose), button(en.viewerNext)])
      click(at, 2);
    expect(dialog).toHaveTextContent("2 / 8");
    // Later ones count: Next clicked fast.
    click(button(en.viewerNext), 1);
    click(button(en.viewerNext), 2);
    expect(dialog).toHaveTextContent("4 / 8");
    click(scrim, 1);
    expect(dialog).not.toBeInTheDocument();
  });

  it.each([
    ["its view is hidden", { hidden: true }],
    ["another session shows", { sessionId: "s2" }],
  ])("closes when %s", async (_, next) => {
    const update = await show({});
    await update(next);
    expect(screen.queryByRole("dialog")).not.toBeInTheDocument();
  });
});
