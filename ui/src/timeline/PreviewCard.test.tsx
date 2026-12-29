import { act, fireEvent, render, screen, within } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewProvider, usePreviewSession } from "../preview";
import type { PreviewItem } from "./fold";
import { PreviewCard } from "./PreviewCard";

const en = resources.en.timeline;
const ID = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab";
const host = (port: number) =>
  `https://preview-0123456789ab-${port}.example.com`;

function serve(items: Preview[]) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const url = String(input);
      calls.push(`${method} ${url}`);
      if (url.includes("/ticket")) {
        return new Response(JSON.stringify({ url: "https://t.example/x" }), {
          status: 201,
        });
      }
      return new Response(JSON.stringify({ items }), { status: 200 });
    }),
  );
  return calls;
}

function stubOpen() {
  const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
  const open = vi.fn(() => tab);
  vi.stubGlobal("open", open);
  return { open, tab };
}

const port: PreviewItem = {
  type: "preview",
  key: "preview:text:b0",
  ports: [{ port: 5173, to: "/", url: `${host(5173)}/` }],
  files: [],
};

const files = (n: number): PreviewItem => ({
  type: "preview",
  key: "preview:text:b1",
  ports: [],
  files: Array.from({ length: n }, (_, i) => ({
    label: `docs/p${i}.html`,
    to: `/web/docs/p${i}.html`,
    url: `${host(0)}/web/docs/p${i}.html`,
    image: false,
    version: "v1",
  })),
});

// images: every second one named by the agent.
const images = (n: number): PreviewItem["files"] =>
  Array.from({ length: n }, (_, i) => ({
    label: `.scratch/s${i}.png`,
    to: `/.scratch/s${i}.png`,
    url: `${host(0)}/.scratch/s${i}.png`,
    image: true,
    version: "v1",
    ...(i % 2 === 0 ? { title: `Shot ${i}` } : {}),
  }));

function ListState() {
  const s = usePreviewSession();
  return <span data-testid="list">{String(s?.listOpen)}</span>;
}

function inSession(item: PreviewItem) {
  return render(
    <PreviewProvider sessionId={ID} enabled>
      <PreviewCard item={item} sessionId={ID} />
      <ListState />
    </PreviewProvider>,
  );
}

afterEach(() => {
  vi.unstubAllGlobals();
  act(() => resetNotices());
});

describe("PreviewCard", () => {
  it("opens a dev server's port in a new tab inside the click", async () => {
    const calls = serve([
      { port: 5173, url: "", listening: true, process: "node" },
    ]);
    const { open, tab } = stubOpen();
    inSession(port);
    expect(screen.getByText("Dev server on port 5173")).toBeInTheDocument();
    await act(async () => {});
    fireEvent.click(screen.getByRole("button", { name: en.previewOpen }));
    expect(open).toHaveBeenCalledWith("", "_blank");
    await act(async () => {});
    expect(calls).toContain(
      `POST /api/sessions/${ID}/previews/5173/ticket?to=%2F`,
    );
    expect(tab.location.href).toBe("https://t.example/x");
  });

  it("says a port that stopped listening and opens it no more", async () => {
    serve([{ port: 5173, url: "", listening: false }]);
    inSession(port);
    await act(async () => {});
    expect(screen.getByText(en.previewStopped)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: en.previewOpen })).toBeDisabled();
  });

  it("copies an address over plain HTTP, where the Clipboard API is missing", async () => {
    serve([]);
    const exec = vi.fn(() => true);
    Object.defineProperty(document, "execCommand", {
      value: exec,
      configurable: true,
      writable: true,
    });
    inSession(port);
    await act(async () => {
      fireEvent.click(screen.getByRole("button", { name: en.previewCopy }));
    });
    expect(exec).toHaveBeenCalledWith("copy");
    expect(
      await screen.findByRole("button", { name: en.codeCopied }),
    ).toBeInTheDocument();
    // "Copied" says it for a moment, not for good.
    expect(
      await screen.findByRole("button", { name: en.previewCopy }),
    ).toBeInTheDocument();
    Reflect.deleteProperty(document, "execCommand");
  });

  it("offers six files and opens the header's list for the rest", async () => {
    serve([]);
    stubOpen();
    inSession(files(8));
    expect(screen.getByText("8 files")).toBeInTheDocument();
    expect(
      screen.getAllByRole("button", { name: /^Open docs\// }),
    ).toHaveLength(6);
    await act(async () => {});
    fireEvent.click(screen.getByRole("button", { name: "+2 more" }));
    expect(screen.getByTestId("list").textContent).toBe("true");
  });

  it("shows images as tiles beside the other files' buttons", async () => {
    serve([]);
    inSession({
      ...port,
      files: [
        ...images(2),
        { ...files(1).files[0], title: "Login mock" },
        files(2).files[1],
      ],
    });
    await act(async () => {});
    const gap = String.fromCharCode(0x2002);
    expect(
      screen.getByText([":5173", "2 images", "2 files"].join(`${gap}·${gap}`), {
        normalizer: (s) => s,
      }),
    ).toBeInTheDocument();
    // The title leads, the filename is small; alone it is there once.
    const named = screen.getByRole("button", { name: "Shot 0.scratch/s0.png" });
    expect(named.querySelector("img")).toHaveAttribute(
      "src",
      `/api/sessions/${ID}/preview-image?path=%2F.scratch%2Fs0.png&v=v1`,
    );
    expect(
      screen.getByRole("button", { name: ".scratch/s1.png" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Open Login mock" }),
    ).toBeInTheDocument();
    expect(
      screen.getByRole("button", { name: "Open docs/p1.html" }),
    ).toBeInTheDocument();
  });

  it("opens the viewer at the first image not shown, with all of them", async () => {
    serve([]);
    const { open } = stubOpen();
    const { container } = inSession({ ...files(0), files: images(9) });
    await act(async () => {});
    expect(container.querySelectorAll(".pv-th")).toHaveLength(6);
    const more = screen.getByRole("button", { name: "Show 4 more images" });
    expect(more).toHaveTextContent("+4");
    fireEvent.click(more);
    expect(screen.getByRole("dialog")).toHaveTextContent("6 / 9");
    expect(open).not.toHaveBeenCalled();
  });

  it("loads a failed tile again once the sandbox is warm", async () => {
    serve([]);
    const at = (enabled: boolean) => (
      <PreviewProvider sessionId={ID} enabled={enabled}>
        <PreviewCard item={{ ...files(0), files: images(2) }} sessionId={ID} />
      </PreviewProvider>
    );
    const { container, rerender } = render(at(false));
    const [first, second] = container.querySelectorAll("img");
    fireEvent.load(first);
    fireEvent.error(second);
    expect(screen.getByText(resources.en.preview.imageFailed)).toBeVisible();
    expect(container.querySelectorAll("img")).toHaveLength(1);
    rerender(at(true));
    await act(async () => {});
    expect(
      screen.queryByText(resources.en.preview.imageFailed),
    ).not.toBeInTheDocument();
    const again = container.querySelectorAll("img");
    expect(again).toHaveLength(2);
    // The loaded one is not asked for again.
    expect(again[0]).toBe(first);
  });

  it("loads a failed tile again on a click and once the viewer has its image", async () => {
    serve([]);
    const { container } = inSession({ ...files(0), files: images(2) });
    await act(async () => {});
    const tiles = () => container.querySelectorAll("img");
    const fail = () => tiles().forEach((img) => fireEvent.error(img));
    fail();
    expect(tiles()).toHaveLength(0);
    fireEvent.click(screen.getByRole("button", { name: /Shot 0/ }));
    expect(tiles()).toHaveLength(1);
    // The same trouble again; then the viewer gets both.
    fail();
    const dialog = screen.getByRole("dialog");
    fireEvent.load(within(dialog).getByRole("img"));
    expect(tiles()).toHaveLength(1);
    fireEvent.keyDown(dialog, { key: "ArrowRight" });
    fireEvent.load(within(dialog).getByRole("img"));
    expect(tiles()).toHaveLength(2);
  });

  it("opens an image in a tab where there is no viewer", async () => {
    const calls = serve([]);
    const { open } = stubOpen();
    render(
      <PreviewCard item={{ ...files(0), files: images(1) }} sessionId={ID} />,
    );
    fireEvent.click(screen.getByRole("button", { name: /^Shot 0/ }));
    expect(open).toHaveBeenCalledWith("", "_blank");
    await act(async () => {});
    expect(calls).toContain(
      `POST /api/sessions/${ID}/previews/0/ticket?to=%2F.scratch%2Fs0.png`,
    );
  });

  it("says a blocked tab in a notice", async () => {
    serve([]);
    vi.stubGlobal(
      "open",
      vi.fn(() => null),
    );
    render(
      <>
        <PreviewCard item={files(1)} sessionId={ID} />
        <Notifications />
      </>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Open docs/p0.html" }));
    const alert = await screen.findByRole("alert");
    expect(alert.querySelector(".tx")?.textContent).toBe(
      resources.en.preview.popupBlocked,
    );
  });
});
