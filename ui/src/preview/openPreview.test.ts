import { waitFor } from "@testing-library/react";

import { openPreview, parsePort } from "./openPreview";

type Answer = { status: number; body: unknown };

function serve(handler: (method: string, url: string) => Promise<Answer>) {
  const calls: string[] = [];
  vi.stubGlobal(
    "fetch",
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const method = init?.method ?? "GET";
      const url = String(input);
      calls.push(`${method} ${url}`);
      const a = await handler(method, url);
      return new Response(JSON.stringify(a.body), { status: a.status });
    }),
  );
  return calls;
}

function fakeWindow() {
  return {
    opener: {} as unknown,
    location: { href: "" },
    close: vi.fn(),
  };
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

describe("parsePort", () => {
  it("takes 1 to 65535, digits only", () => {
    expect(parsePort(" 8080 ")).toBe(8080);
    expect(parsePort("1")).toBe(1);
    expect(parsePort("65535")).toBe(65535);
    for (const bad of ["", "0", "65536", "99999", "-1", "80.5", "1e3", "abc"]) {
      expect(parsePort(bad)).toBeNull();
    }
  });
});

describe("openPreview", () => {
  it("opens the new tab inside the click, before the ticket arrives", async () => {
    let release: (a: Answer) => void = () => {};
    const calls = serve(
      () =>
        new Promise<Answer>((r) => {
          release = r;
        }),
    );
    const win = fakeWindow();
    const open = vi
      .spyOn(window, "open")
      .mockReturnValue(win as unknown as Window);
    const done = openPreview("s1", 5173);
    expect(open).toHaveBeenCalledWith("", "_blank");
    expect(win.opener).toBeNull();
    expect(win.location.href).toBe("");
    await waitFor(() => expect(calls).toHaveLength(1));
    expect(calls).toEqual(["POST /api/sessions/s1/previews/5173/ticket"]);
    release({
      status: 200,
      body: { url: "https://t.example/x", expiresAt: "2026-12-05T10:00:00Z" },
    });
    expect(await done).toBe("opened");
    expect(win.location.href).toBe("https://t.example/x");
    expect(win.close).not.toHaveBeenCalled();
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("asks for the ticket with the path it lands on", async () => {
    const calls = serve(async () => ({
      status: 200,
      body: { url: "https://t.example/y", expiresAt: "x" },
    }));
    vi.spyOn(window, "open").mockReturnValue(fakeWindow() as unknown as Window);
    expect(await openPreview("s1", 0, "/docs/a b.html")).toBe("opened");
    expect(calls).toEqual([
      "POST /api/sessions/s1/previews/0/ticket?to=%2Fdocs%2Fa%20b.html",
    ]);
  });

  it("closes the tab and gives the code when the ticket is refused", async () => {
    serve(async () => ({ status: 409, body: { code: "session_archived" } }));
    const win = fakeWindow();
    vi.spyOn(window, "open").mockReturnValue(win as unknown as Window);
    expect(await openPreview("s1", 8081)).toBe("session_archived");
    expect(win.close).toHaveBeenCalled();
  });

  it("says blocked and asks for no ticket when the browser blocks the tab", async () => {
    const calls = serve(async () => ({ status: 500, body: {} }));
    vi.spyOn(window, "open").mockReturnValue(null);
    expect(await openPreview("s1", 5173)).toBe("blocked");
    expect(calls).toEqual([]);
  });
});
