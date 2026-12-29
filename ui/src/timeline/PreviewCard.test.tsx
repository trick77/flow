import { act, fireEvent, render, screen } from "@testing-library/react";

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
});
