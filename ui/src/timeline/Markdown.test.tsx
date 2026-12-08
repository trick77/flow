import { act, fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewProvider } from "../preview";

import { Markdown, parseBlocks } from "./Markdown";

function html(text: string): HTMLElement {
  return render(<Markdown text={text} />).container;
}

describe("Markdown", () => {
  it("renders the demo answer: inline code, a table, a closing paragraph", () => {
    const el = html(
      "Done. The width now lives in `user_prefs.sidebar_width` and comes back.\n\n| Step | Result | Time |\n| --- | --- | ---: |\n| go test | 1'284 passed | 38.2 s |\n\nNothing is pushed yet.",
    );
    expect(el.querySelectorAll("p")).toHaveLength(2);
    expect(el.querySelector("p code")?.textContent).toBe(
      "user_prefs.sidebar_width",
    );
    const ths = [...el.querySelectorAll("th")].map((th) => th.textContent);
    expect(ths).toEqual(["Step", "Result", "Time"]);
    const tds = el.querySelectorAll("td");
    expect([...tds].map((td) => td.textContent)).toEqual([
      "go test",
      "1'284 passed",
      "38.2 s",
    ]);
    expect((tds[2] as HTMLElement).style.textAlign).toBe("right");
  });

  it("renders fenced code with its language, unterminated too", () => {
    const el = html(
      'Before:\n\n```go\nschema := fmt.Sprintf("t_%x")\n```\nAfter',
    );
    expect(el.querySelector(".code-lang")?.textContent).toBe("go");
    expect(el.querySelector("pre code")?.textContent).toBe(
      'schema := fmt.Sprintf("t_%x")',
    );
    expect(el.querySelectorAll("p")).toHaveLength(2);
    const open = html("```\nhalf written");
    expect(open.querySelector("pre code")?.textContent).toBe("half written");
    expect(open.querySelector(".code-lang")).toBeNull();
  });

  it("renders lists, headings, bold, italics and links", () => {
    const el = html(
      "# Plan\n\n- A **queued** message\n  wraps here\n- _Send now_ and *Remove*\n\n1. one\n2. [two](https://example.com/x)\n## Next",
    );
    expect([...el.querySelectorAll("h4")].map((h) => h.textContent)).toEqual([
      "Plan",
      "Next",
    ]);
    const ul = el.querySelectorAll("ul li");
    expect(ul).toHaveLength(2);
    expect(ul[0].textContent).toBe("A queued message wraps here");
    expect(ul[0].querySelector("strong")?.textContent).toBe("queued");
    expect([...ul[1].querySelectorAll("em")].map((e) => e.textContent)).toEqual(
      ["Send now", "Remove"],
    );
    const a = el.querySelector("ol a") as HTMLAnchorElement;
    expect(a.href).toBe("https://example.com/x");
    expect(a.rel).toBe("noopener noreferrer");
    expect(el.querySelectorAll("ol li")).toHaveLength(2);
  });

  it("keeps markup characters that are not markup as text", () => {
    const el = html(
      "a * b * c, snake_case_name, [no](javascript:alert(1)) <b>x</b>",
    );
    expect(el.querySelector("em")).toBeNull();
    expect(el.querySelector("a")).toBeNull();
    expect(el.querySelector("b")).toBeNull();
    expect(el.textContent).toBe(
      "a * b * c, snake_case_name, [no](javascript:alert(1)) <b>x</b>",
    );
  });

  it("reads a table header without separator as a paragraph", () => {
    expect(parseBlocks("| a | b |")).toEqual([
      { type: "p", text: "| a | b |" },
    ]);
    expect(parseBlocks("| a | b |\n| :-: | :-- |\n| 1 |")).toEqual([
      {
        type: "table",
        head: ["a", "b"],
        align: ["center", "left"],
        rows: [["1"]],
      },
    ]);
  });

  it("ends a list at the next block", () => {
    expect(parseBlocks("- a\n```\nx\n```\r\ntext\n1) b")).toEqual([
      { type: "ul", items: ["a"] },
      { type: "code", lang: "", code: "x" },
      { type: "p", text: "text" },
      { type: "ol", items: ["b"], start: 1 },
    ]);
  });

  it("keeps a numbered list split by blank lines as one list", () => {
    expect(
      parseBlocks("1. Add the route\n\n2. Wire the handler\n\n\n3. Test"),
    ).toEqual([
      {
        type: "ol",
        items: ["Add the route", "Wire the handler", "Test"],
        start: 1,
      },
    ]);
    const el = html("1. a\n\n2. b\n\nAfter.\n\n- c\n\n- d");
    expect(el.querySelectorAll("ol")).toHaveLength(1);
    expect(el.querySelectorAll("ol li")).toHaveLength(2);
    expect(el.querySelector("ol")).not.toHaveAttribute("start");
    expect(el.querySelectorAll("ul li")).toHaveLength(2);
    expect(el.querySelector("p")?.textContent).toBe("After.");
  });

  it("starts a numbered list at its first item's number", () => {
    const el = html("Some text.\n\n3. foo\n4. bar");
    expect(el.querySelector("ol")).toHaveAttribute("start", "3");
    expect(parseBlocks("3. foo")).toEqual([
      { type: "ol", items: ["foo"], start: 3 },
    ]);
  });

  it("closes a fence only on a bare run of its character, at least as long", () => {
    // An inner fence with an info string does not close the block.
    expect(parseBlocks("```markdown\n```bash\nmake\n```  \nafter")).toEqual([
      { type: "code", lang: "markdown", code: "```bash\nmake" },
      { type: "p", text: "after" },
    ]);
    // A four-backtick block keeps a whole three-backtick example; a longer
    // run closes it.
    expect(
      parseBlocks("````md\n# Title\n```bash\nmake\n```\n`````\nafter"),
    ).toEqual([
      { type: "code", lang: "md", code: "# Title\n```bash\nmake\n```" },
      { type: "p", text: "after" },
    ]);
    // Tildes do not close a backtick block.
    expect(parseBlocks("```\n~~~\nx\n```")).toEqual([
      { type: "code", lang: "", code: "~~~\nx" },
    ]);
  });
});

describe("Markdown addresses", () => {
  const ID = "0190a1b2-c3d4-7e5f-8a9b-0123456789ab";
  const host = (port: number) =>
    `https://preview-0123456789ab-${port}.example.com`;

  afterEach(() => {
    vi.unstubAllGlobals();
    act(() => resetNotices());
  });

  // told is the body of the error notice a failed open put up.
  const told = async () =>
    (await screen.findByRole("alert")).querySelector(".tx")?.textContent;

  it("links a bare address, its punctuation left out", () => {
    const el = html("See https://example.com/a?b=1. Then (http://x.example).");
    const links = [...el.querySelectorAll("a")];
    expect(links.map((a) => a.getAttribute("href"))).toEqual([
      "https://example.com/a?b=1",
      "http://x.example",
    ]);
    expect(el.textContent).toBe(
      "See https://example.com/a?b=1. Then (http://x.example).",
    );
  });

  it("links no address in code", () => {
    const el = html("`https://example.com/`\n\n```\nhttps://example.com/\n```");
    expect(el.querySelectorAll("a")).toHaveLength(0);
  });

  it("opens the session's preview address signed in", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async (input: RequestInfo | URL) =>
        String(input).endsWith("/ticket")
          ? new Response(JSON.stringify({ url: "https://t.example/" }), {
              status: 201,
            })
          : new Response(JSON.stringify({ items: [] }), { status: 200 }),
      ),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    const { container } = render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <Markdown text={`Open ${host(0)}/web/a.html or https://example.com/`} />
      </PreviewProvider>,
    );
    const [preview, other] = [...container.querySelectorAll("a")];
    const ev = new MouseEvent("click", { bubbles: true, cancelable: true });
    preview.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(open).toHaveBeenCalledWith("", "_blank");
    await act(async () => {});
    const fetchMock = vi.mocked(fetch);
    expect(String(fetchMock.mock.calls[0][0])).toBe(
      `/api/sessions/${ID}/previews/0/ticket?to=%2Fweb%2Fa.html`,
    );
    // Any other address stays a plain link: no ticket, no tab of ours.
    open.mockClear();
    other.addEventListener("click", (e) => e.preventDefault());
    other.dispatchEvent(
      new MouseEvent("click", { bubbles: true, cancelable: true }),
    );
    expect(open).not.toHaveBeenCalled();
  });

  it("renders [url](url) as one link, opening one tab", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Promise.resolve(
          new Response(JSON.stringify({ url: "https://t.example/" }), {
            status: 201,
          }),
        ),
      ),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    const url = `${host(5173)}/`;
    const { container } = render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <Markdown text={`See [${url}](${url}).`} />
      </PreviewProvider>,
    );
    const links = container.querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0].textContent).toBe(url);
    fireEvent.click(links[0]);
    await act(async () => {});
    expect(open).toHaveBeenCalledTimes(1);
    expect(vi.mocked(fetch)).toHaveBeenCalledTimes(1);
  });

  it("opens a preview address signed in on a middle click, sending a referrer", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Promise.resolve(
          new Response(JSON.stringify({ url: "https://t.example/" }), {
            status: 201,
          }),
        ),
      ),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    const { container } = render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <Markdown text={`Open ${host(5173)}/ or https://example.com/`} />
      </PreviewProvider>,
    );
    const [preview, other] = [...container.querySelectorAll("a")];
    // The browser's own navigation (context menu) keeps Flow's origin as
    // Referer: no noreferrer on a preview link, on every other one.
    expect(preview.getAttribute("rel")).toBe("noopener");
    expect(other.getAttribute("rel")).toBe("noopener noreferrer");
    const ev = new MouseEvent("auxclick", {
      bubbles: true,
      cancelable: true,
      button: 1,
    });
    preview.dispatchEvent(ev);
    expect(ev.defaultPrevented).toBe(true);
    expect(open).toHaveBeenCalledTimes(1);
    await act(async () => {});
    expect(vi.mocked(fetch)).toHaveBeenCalledTimes(1);
    // A right button's auxclick is the browser's.
    const right = new MouseEvent("auxclick", {
      bubbles: true,
      cancelable: true,
      button: 2,
    });
    preview.dispatchEvent(right);
    expect(right.defaultPrevented).toBe(false);
    expect(open).toHaveBeenCalledTimes(1);
  });

  it("says why a preview address did not open, keeping its href", async () => {
    vi.stubGlobal(
      "open",
      vi.fn(() => null),
    );
    const url = `${host(5173)}/app`;
    const { container } = render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <Markdown text={`Open ${url}`} />
        <Notifications />
      </PreviewProvider>,
    );
    const link = container.querySelector("a");
    fireEvent.click(link!);
    expect(await told()).toBe(resources.en.preview.popupBlocked);
    expect(link?.getAttribute("href")).toBe(url);
  });

  it("says an error code of a refused ticket", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(async () =>
        Promise.resolve(
          new Response(JSON.stringify({ code: "not_found" }), { status: 404 }),
        ),
      ),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    vi.stubGlobal(
      "open",
      vi.fn(() => tab),
    );
    const { container } = render(
      <PreviewProvider sessionId={ID} enabled={false}>
        <Markdown text={`Open ${host(5173)}/`} />
        <Notifications />
      </PreviewProvider>,
    );
    fireEvent.click(container.querySelector("a")!);
    expect(await told()).toBe(
      `${resources.en.preview.openFailed} ${resources.en.errors.not_found}`,
    );
    expect(tab.close).toHaveBeenCalled();
  });
});
