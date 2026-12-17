import { act, fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewProvider } from "../preview";

import { Markdown, MarkdownExtras } from "./Markdown";

function html(text: string): HTMLElement {
  return render(<Markdown text={text} />).container;
}

// blocks lists the rendered top-level elements, "tag text" each; a code
// block's text is its code, without the bar above it.
function blocks(el: HTMLElement): string[] {
  return [...el.children].map((c) => {
    const text = c.querySelector("pre")?.textContent ?? c.textContent;
    return `${c.className || c.tagName.toLowerCase()} ${text?.trim()}`;
  });
}

const texts = (el: Element, selector: string) =>
  [...el.querySelectorAll(selector)].map((e) => e.textContent);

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

  it("copies a code block's text without the fence", async () => {
    const tl = resources.en.timeline;
    const writeText = vi.fn(() => Promise.resolve());
    vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
    try {
      html("Prompt:\n\n```text\nline one\n\nline two\n```\n\nDone.");
      // An icon alone: no word in the button, its name is also its tooltip.
      const idle = screen.getByRole("button", { name: tl.codeCopyLabel });
      expect(idle).toHaveTextContent("");
      expect(idle).toHaveAttribute("title", tl.codeCopyLabel);
      await act(async () => {
        fireEvent.click(idle);
      });
      expect(writeText).toHaveBeenCalledWith("line one\n\nline two");
      const done = screen.getByRole("button", { name: tl.codeCopied });
      expect(done).toHaveTextContent("");
      expect(done).toHaveAttribute("title", tl.codeCopied);
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it("renders lists, headings, bold, italics and links", () => {
    const el = html(
      "# Plan\n\n- A **queued** message\n  wraps here\n- _Send now_ and *Remove*\n\n1. one\n2. [two](https://example.com/x)\n## Next",
    );
    expect(texts(el, "h3, h4")).toEqual(["Plan", "Next"]);
    const ul = el.querySelectorAll("ul li");
    expect(ul).toHaveLength(2);
    expect(ul[0]).toHaveTextContent(/^A queued message wraps here$/);
    expect(ul[0].querySelector("strong")?.textContent).toBe("queued");
    expect([...ul[1].querySelectorAll("em")].map((e) => e.textContent)).toEqual(
      ["Send now", "Remove"],
    );
    const a = el.querySelector("ol a") as HTMLAnchorElement;
    expect(a.href).toBe("https://example.com/x");
    expect(a.rel).toBe("noopener noreferrer");
    expect(el.querySelectorAll("ol li")).toHaveLength(2);
  });

  it("shows too deeply nested quotes as written, then tries again", () => {
    const deep = ">".repeat(5000) + " x";
    const error = vi.spyOn(console, "error").mockImplementation(() => {});
    const { container, rerender } = render(<Markdown text={deep} />);
    expect(container.querySelector(".md-plain")?.textContent).toBe(deep);
    expect(error).toHaveBeenCalled();
    rerender(<Markdown text="# fine" />);
    expect(blocks(container)).toEqual(["h3 fine"]);
    error.mockRestore();
  });

  it("shows raw HTML as literal text", () => {
    const el = html(
      "<script>alert(1)</script>\n\nA <b>x</b> and Map<string, T>.\n\n<img src=https://example.com/x.png>",
    );
    expect(el.querySelector("script, b, img, string")).toBeNull();
    expect(el).toHaveTextContent(
      "<script>alert(1)</script> A <b>x</b> and Map<string, T>. <img src=https://example.com/x.png>",
    );
  });

  it("never renders an image, only a link to it", () => {
    const el = html(
      "![shot](https://example.com/a.png) ![](https://example.com/b.png) ![local](./c.png)",
    );
    expect(el.querySelector("img")).toBeNull();
    expect(
      [...el.querySelectorAll("a")].map((a) => [
        a.getAttribute("href"),
        a.textContent,
      ]),
    ).toEqual([
      ["https://example.com/a.png", "shot"],
      ["https://example.com/b.png", "https://example.com/b.png"],
    ]);
    expect(el.textContent).toContain("local (./c.png)");
    expect(html("![](./shot.png)").textContent).toBe("./shot.png");
  });

  it.each([
    ["[Cards](src/a.ts:42)", "Cards (src/a.ts:42)"],
    ["[x](javascript:alert)", "x (javascript:alert)"],
    ["[mail](mailto:a@example.com)", "mail (mailto:a@example.com)"],
  ])("shows the target of %s as text", (text, want) => {
    const el = html(text);
    expect(el.querySelector("a, img")).toBeNull();
    expect(el.textContent).toBe(want);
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
    expect(
      (await screen.findByRole("alert")).querySelector(".tx")?.textContent,
    ).toBe(resources.en.preview.popupBlocked);
    expect(link?.getAttribute("href")).toBe(url);
  });
});

describe("Markdown extras", () => {
  const extras = {
    inlineCode: (text: string) =>
      text === "known" ? <a className="made-code">{text}</a> : undefined,
    image: (src: string, alt: string) =>
      /^[A-Za-z0-9._-]+\.svg$/.test(src) ? (
        <figure className="made-fig">
          <img src={`/files/${src}`} alt={alt} />
        </figure>
      ) : undefined,
  };

  it("renders what a caller takes of inline code, the rest as code", () => {
    const el = render(
      <MarkdownExtras.Provider value={extras}>
        <Markdown text="Ask `known` or `other`." />
      </MarkdownExtras.Provider>,
    ).container;
    expect(el.querySelector("a.made-code")?.textContent).toBe("known");
    const codes = el.querySelectorAll("code");
    expect(codes).toHaveLength(1);
    expect(codes[0].textContent).toBe("other");
  });

  it("renders what a caller takes of images, the rest as always", () => {
    const el = render(
      <MarkdownExtras.Provider value={extras}>
        <Markdown text="![Dia](dia.svg) ![Pic](https://example.com/x.svg) ![File](../x.svg)" />
      </MarkdownExtras.Provider>,
    ).container;
    const figs = el.querySelectorAll("figure.made-fig");
    expect(figs).toHaveLength(1);
    expect(figs[0].querySelector("img")?.getAttribute("src")).toBe(
      "/files/dia.svg",
    );
    expect(figs[0].querySelector("img")?.getAttribute("alt")).toBe("Dia");
    expect(el.querySelector("a")?.getAttribute("href")).toBe(
      "https://example.com/x.svg",
    );
    expect(el.textContent).toContain("File (../x.svg)");
  });

  it("stands a picture it takes alone, out of any paragraph", () => {
    const el = render(
      <MarkdownExtras.Provider value={extras}>
        <Markdown text={"Before.\n\n![Dia](dia.svg)\n\nAfter."} />
      </MarkdownExtras.Provider>,
    ).container;
    // No <p> around the figure (a figure may not live in one).
    expect(el.querySelector("p figure")).toBeNull();
    expect(el.querySelector("figure.made-fig")?.parentElement).toBe(el);
    expect([...el.querySelectorAll("p")].map((p) => p.textContent)).toEqual([
      "Before.",
      "After.",
    ]);
  });

  it("renders code and images as always without the caller's context", () => {
    const el = html("Ask `known` and ![Dia](dia.svg).");
    expect(el.querySelector("code")?.textContent).toBe("known");
    expect(el.querySelector("img")).toBeNull();
    expect(el.textContent).toContain("Dia (dia.svg)");
  });
});
