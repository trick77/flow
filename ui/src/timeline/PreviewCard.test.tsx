import { act, fireEvent, render, screen } from "@testing-library/react";

import type { Preview } from "../api/types.gen";
import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewButton, PreviewProvider, usePreviewSession } from "../preview";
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
  })),
});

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

  it("gives each address of a port its row, opened where it leads", async () => {
    const calls = serve([
      { port: 5173, url: "", listening: true, process: "node" },
    ]);
    stubOpen();
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    inSession({
      ...port,
      ports: [
        { port: 5173, to: "/", url: `${host(5173)}/` },
        {
          port: 5173,
          to: "/#/settings",
          url: `${host(5173)}/#/settings`,
        },
      ],
    });
    // One port, one title.
    expect(screen.getByText("Dev server on port 5173")).toBeInTheDocument();
    const opens = screen.getAllByRole("button", { name: en.previewOpen });
    expect(opens).toHaveLength(2);
    await act(async () => {});
    fireEvent.click(opens[1]);
    await act(async () => {});
    expect(calls).toContain(
      `POST /api/sessions/${ID}/previews/5173/ticket?to=%2F%23%2Fsettings`,
    );
    fireEvent.click(screen.getAllByRole("button", { name: en.previewCopy })[1]);
    await act(async () => {});
    expect(writeText).toHaveBeenCalledWith(`${host(5173)}/#/settings`);
  });

  it("says a port that stopped listening and opens it no more", async () => {
    serve([{ port: 5173, url: "", listening: false }]);
    inSession(port);
    await act(async () => {});
    expect(screen.getByText(en.previewStopped)).toBeInTheDocument();
    expect(screen.getByRole("button", { name: en.previewOpen })).toBeDisabled();
  });

  it("opens a stray, which the header's button shows from then on", async () => {
    const name = new RegExp(`^${resources.en.preview.button}`);
    const items: Preview[] = [
      { port: 3000, url: "", listening: true },
      { port: 5173, url: "", listening: true, stray: true },
    ];
    const calls = serve(items);
    const { tab } = stubOpen();
    render(
      <PreviewProvider sessionId={ID} enabled>
        <PreviewButton sessionId={ID} sandboxWarm />
        <PreviewCard item={port} sessionId={ID} />
      </PreviewProvider>,
    );
    expect(await screen.findByRole("button", { name })).toHaveTextContent(
      ":3000",
    );
    expect(screen.queryByText(en.previewStopped)).toBeNull();
    const open = screen.getByRole("button", { name: en.previewOpen });
    expect(open).toBeEnabled();
    const reads = () => calls.filter((c) => c.endsWith("/previews")).length;
    const before = reads();
    // The ticket opens it: the next read says so.
    items[1] = { ...items[1], stray: false };
    fireEvent.click(open);
    await act(async () => {});
    expect(tab.location.href).toBe("https://t.example/x");
    expect(reads()).toBe(before + 1);
    expect(screen.getByRole("button", { name })).toHaveTextContent(
      `${resources.en.preview.button}2`,
    );
  });

  it("trusts only a read taken after it appeared", async () => {
    let listening = false;
    const calls: string[] = [];
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) => {
        calls.push(String(input));
        return new Response(
          JSON.stringify({ items: [{ port: 5173, url: "", listening }] }),
          { status: 200 },
        );
      }),
    );
    const card = (on: boolean) => (
      <PreviewProvider sessionId={ID} enabled>
        {on && <PreviewCard item={port} sessionId={ID} />}
      </PreviewProvider>
    );
    const { rerender } = render(card(false));
    // The shared poll read before the server started: not listening.
    await act(async () => {});
    expect(calls).toHaveLength(1);
    listening = true;
    rerender(card(true));
    // That old read does not count: the button stays open.
    expect(screen.queryByText(en.previewStopped)).toBeNull();
    expect(
      screen.getByRole("button", { name: en.previewOpen }),
    ).not.toBeDisabled();
    await act(async () => {});
    // The card asked for a read of its own.
    expect(calls).toHaveLength(2);
    expect(screen.queryByText(en.previewStopped)).toBeNull();
  });

  it("says the sandbox is not running and opens nothing then", () => {
    serve([]);
    render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <PreviewCard item={port} sessionId={ID} />
      </PreviewProvider>,
    );
    expect(
      screen.getByText(resources.en.preview.sandboxDown),
    ).toBeInTheDocument();
    expect(screen.getByRole("button", { name: en.previewOpen })).toBeDisabled();
  });

  it("offers six files and opens the header's list for the rest", async () => {
    serve([]);
    stubOpen();
    inSession(files(8));
    expect(screen.getByText("8 files to look at")).toBeInTheDocument();
    expect(
      screen.getAllByRole("button", { name: /^Open docs\// }),
    ).toHaveLength(6);
    await act(async () => {});
    fireEvent.click(screen.getByRole("button", { name: "+2 more" }));
    expect(screen.getByTestId("list").textContent).toBe("true");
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

  it("copies a port's address", async () => {
    serve([]);
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    inSession(port);
    fireEvent.click(screen.getByRole("button", { name: en.previewCopy }));
    await act(async () => {});
    expect(writeText).toHaveBeenCalledWith(`${host(5173)}/`);
    expect(
      screen.getByRole("button", { name: en.previewCopied }),
    ).toBeInTheDocument();
  });
});
