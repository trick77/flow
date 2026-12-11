import { act, fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Notifications, resetNotices } from "../notify";
import { PreviewProvider, SessionByShort } from "../preview";

import { Markdown } from "./Markdown";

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

  describe("code copy", () => {
    const tl = resources.en.timeline;
    afterEach(() => {
      vi.unstubAllGlobals();
    });

    it("copies the block's text without the fence", async () => {
      const writeText = vi.fn(() => Promise.resolve());
      vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
      html("Prompt:\n\n```text\nline one\n\nline two\n```\n\nDone.");
      await act(async () => {
        fireEvent.click(screen.getByRole("button", { name: tl.codeCopyLabel }));
      });
      expect(writeText).toHaveBeenCalledWith("line one\n\nline two");
      expect(
        screen.getByRole("button", { name: tl.codeCopied }),
      ).toBeInTheDocument();
    });

    it("gives each block its own button and outcome", async () => {
      const writeText = vi.fn(() => Promise.resolve());
      vi.stubGlobal("navigator", { ...navigator, clipboard: { writeText } });
      html("```\nfirst\n```\n\n```go\nsecond\n```");
      const buttons = screen.getAllByRole("button", { name: tl.codeCopyLabel });
      expect(buttons).toHaveLength(2);
      await act(async () => {
        fireEvent.click(buttons[1]!);
      });
      expect(writeText).toHaveBeenCalledWith("second");
      expect(
        screen.getAllByRole("button", { name: tl.codeCopyLabel }),
      ).toHaveLength(1);
    });

    it("says when the copy failed, then offers it again", async () => {
      vi.useFakeTimers();
      vi.stubGlobal("navigator", {
        ...navigator,
        clipboard: { writeText: () => Promise.reject(new Error("no")) },
      });
      try {
        html("```\nx\n```");
        await act(async () => {
          fireEvent.click(
            screen.getByRole("button", { name: tl.codeCopyLabel }),
          );
        });
        expect(
          screen.getByRole("button", { name: tl.codeCopyFailed }),
        ).toBeInTheDocument();
        act(() => vi.advanceTimersByTime(1500));
        expect(
          screen.getByRole("button", { name: tl.codeCopyLabel }),
        ).toBeInTheDocument();
      } finally {
        vi.useRealTimers();
      }
    });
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

  it("keeps markup characters that are not markup as text", () => {
    const el = html(
      "a * b * c, snake_case_name, [no](javascript:alert(1)) <b>x</b>",
    );
    expect(el.querySelector("em")).toBeNull();
    expect(el.querySelector("a")).toBeNull();
    expect(el.querySelector("b")).toBeNull();
    expect(el.textContent).toBe(
      "a * b * c, snake_case_name, no (javascript:alert(1)) <b>x</b>",
    );
  });

  it("shows what looks like a reference definition as text", () => {
    const warn = html("[WARN]: failed\n\nnext");
    expect(blocks(warn)).toEqual(["p [WARN]: failed", "p next"]);
    const ref = html("[1]: https://a.example");
    expect(ref.textContent).toBe("[1]: https://a.example");
    expect(ref.querySelector("a")).toHaveAttribute("href", "https://a.example");
  });

  it("underlines no heading", () => {
    expect(blocks(html("Here are the steps:\n-"))).toEqual([
      "p Here are the steps:\n-",
    ]);
    expect(blocks(html("text\n---"))).toEqual(["p text", "hr "]);
    expect(blocks(html("text\n==="))).toEqual(["p text\n==="]);
  });

  it("renders the Markdown between tags", () => {
    const task = html("<task>\nline one\n- item **b**\n</task>\n\nafter");
    expect(texts(task, "li strong")).toEqual(["b"]);
    expect(task).toHaveTextContent("<task> line one item b </task> after");
    const note = html("<!-- note\n\n# Head\n\n- a");
    expect(blocks(note)).toEqual(["p <!-- note", "h3 Head", "ul a"]);
  });

  it.each([
    ["lists", "- ".repeat(1000) + "x"],
    ["quotes", ">".repeat(5000) + " x"],
  ])("shows too deeply nested %s as written, then tries again", (_, deep) => {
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

  it("reads a table header without separator as a paragraph", () => {
    expect(blocks(html("| a | b |"))).toEqual(["p | a | b |"]);
    const el = html("| a | b |\n| :-: | :-- |\n| 1 |");
    expect(el.querySelector(".tbl > table")).not.toBeNull();
    expect(texts(el, "th")).toEqual(["a", "b"]);
    expect(
      [...el.querySelectorAll<HTMLElement>("th, td")].map(
        (c) => c.style.textAlign,
      ),
    ).toEqual(["center", "left", "center", "left"]);
    // A short row is filled up.
    expect(texts(el, "td")).toEqual(["1", ""]);
  });

  it("keeps an escaped pipe inside its cell", () => {
    const el = html("| a | b |\n| - | - |\n| x \\| y | `p \\| q` |");
    expect(texts(el, "td")).toEqual(["x | y", "p | q"]);
  });

  it("ends a list at the next block", () => {
    const el = html("- a\n```\nx\n```\r\ntext\n1) b");
    expect(blocks(el)).toEqual(["ul a", "code-wrap x", "p text", "ol b"]);
  });

  it("keeps a numbered list split by blank lines as one list", () => {
    const steps = html("1. Add the route\n\n2. Wire the handler\n\n\n3. Test");
    expect(steps.querySelectorAll("ol")).toHaveLength(1);
    expect(texts(steps, "ol > li > p")).toEqual([
      "Add the route",
      "Wire the handler",
      "Test",
    ]);
    const el = html("1. a\n\n2. b\n\nAfter.\n\n- c\n\n- d");
    expect(el.querySelectorAll("ol")).toHaveLength(1);
    expect(el.querySelectorAll("ol li")).toHaveLength(2);
    expect(el.querySelector("ol")).not.toHaveAttribute("start");
    expect(el.querySelectorAll("ul li")).toHaveLength(2);
    expect(texts(el, ":scope > p")).toEqual(["After."]);
  });

  it("starts a numbered list at its first item's number", () => {
    const el = html("Some text.\n\n3. foo\n4. bar");
    expect(el.querySelector("ol")).toHaveAttribute("start", "3");
    const alone = html("3. foo");
    expect(alone.querySelector("ol")).toHaveAttribute("start", "3");
    expect(texts(alone, "li")).toEqual(["foo"]);
  });

  it("closes a fence only on a bare run of its character, at least as long", () => {
    // An inner fence with an info string does not close the block.
    const inner = html("```markdown\n```bash\nmake\n```  \nafter");
    expect(texts(inner, ".code-lang, pre > code, p")).toEqual([
      "markdown",
      "```bash\nmake",
      "after",
    ]);
    // A four-backtick block keeps a whole three-backtick example; a longer
    // run closes it.
    const four = html("````md\n# Title\n```bash\nmake\n```\n`````\nafter");
    expect(texts(four, ".code-lang, pre > code, p")).toEqual([
      "md",
      "# Title\n```bash\nmake\n```",
      "after",
    ]);
    // Tildes do not close a backtick block.
    const tildes = html("```\n~~~\nx\n```");
    expect(texts(tildes, ".code-lang, pre > code")).toEqual(["~~~\nx"]);
  });

  it("drops only the code's closing newline and takes an empty block", () => {
    expect(texts(html("```\na\n\n```"), "pre > code")).toEqual(["a\n"]);
    expect(texts(html("```go\n```"), "pre > code")).toEqual([""]);
  });

  it("nests lists", () => {
    const el = html("- a\n  - b\n    - c\n- d\n\n1. x\n   - y\n2. z");
    expect(texts(el, ":scope > ul > li > ul > li > ul > li")).toEqual(["c"]);
    expect(el.querySelectorAll(":scope > ul > li")).toHaveLength(2);
    expect(texts(el, ":scope > ol > li > ul > li")).toEqual(["y"]);
    expect(el.querySelectorAll(":scope > ol > li")).toHaveLength(2);
  });

  it("keeps three heading levels below the page's own", () => {
    const el = html("# 1\n\n## 2\n\n### 3\n\n#### 4\n\n##### 5\n\n###### 6");
    expect(blocks(el)).toEqual([
      "h3 1",
      "h4 2",
      "h5 3",
      "h5 4",
      "h5 5",
      "h5 6",
    ]);
  });

  it("renders quotes and rules", () => {
    const el = html("> quoted\n> - item\n\n---\n\nAfter");
    expect(texts(el, "blockquote > p")).toEqual(["quoted"]);
    expect(texts(el, "blockquote li")).toEqual(["item"]);
    expect(el.querySelectorAll(":scope > hr")).toHaveLength(1);
  });

  it("strikes through only between double tildes", () => {
    const el = html("~4 min, ~5 min, ~~gone~~");
    expect(texts(el, "del")).toEqual(["gone"]);
    expect(el.textContent).toBe("~4 min, ~5 min, gone");
  });

  it("renders a task list's boxes disabled, named by their items", () => {
    const el = html("- [x] done\n- [ ] open\n- plain");
    const done = screen.getByRole("checkbox", { name: "done" });
    const open = screen.getByRole("checkbox", { name: "open" });
    expect(done).toBeChecked();
    expect(open).not.toBeChecked();
    expect(done).toBeDisabled();
    expect(open).toBeDisabled();
    expect(texts(el, "li.task-list-item")).toHaveLength(2);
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

  it("nests no link in an image's link", () => {
    const el = html(
      "[![build](https://example.com/b.svg)](https://example.com/ci)",
    );
    const links = el.querySelectorAll("a");
    expect(links).toHaveLength(1);
    expect(links[0]).toHaveAttribute("href", "https://example.com/ci");
    expect(links[0].textContent).toBe("build");
    expect(el.querySelector("img")).toBeNull();
  });

  it.each([
    ["[Cards](src/a.ts:42)", "Cards (src/a.ts:42)"],
    ["[**Cards** x](src/a.ts)", "Cards x (src/a.ts)"],
    ["[Ä](<src/ä b.ts>)", "Ä (src/ä b.ts)"],
    ["[`src/a.ts:42`](src/a.ts:42)", "src/a.ts:42"],
    ["[](src/a.ts:42)", "src/a.ts:42"],
    ["[x]()", "x"],
    ["[x](javascript:alert)", "x (javascript:alert)"],
    ["[mail](mailto:a@example.com)", "mail (mailto:a@example.com)"],
    ["a@example.com <b@example.com>", "a@example.com b@example.com"],
    ["![alt](./shot.png)", "alt (./shot.png)"],
  ])("shows the target of %s as text", (text, want) => {
    const el = html(text);
    expect(el.querySelector("a, img")).toBeNull();
    expect(el.textContent).toBe(want);
  });

  it("keeps a footnote's links plain text", () => {
    const el = html("note[^1]\n\n[^1]: the note");
    expect(el.querySelector("a")).toBeNull();
    expect(el).toHaveTextContent(/^note1 the note$/);
  });

  it("renders every prefix of a text being written", () => {
    const doc =
      "# T\n\nA **b** _c_ ~~d~~ `e` [f](https://example.com/f) ![g](https://example.com/g)\n\n- h\n  - [x] i\n\n1. j\n\n> k\n\n| l | m |\n| - | -: |\n| n | o |\n\n---\n\n<b>p</b>\n\n```go\nq\n```\n\nr[^1]\n\n[^1]: s\n";
    const { container, rerender } = render(<Markdown text="" />);
    for (let n = 1; n <= doc.length; n++) {
      rerender(<Markdown text={doc.slice(0, n)} />);
      expect(container.querySelector("img, b")).toBeNull();
      expect(container.querySelector("a a")).toBeNull();
    }
    expect(texts(container, "h3, del, td, pre code, sup")).toEqual([
      "T",
      "d",
      "n",
      "o",
      "q",
      "1",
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

  it("keeps an address's own port, path, query, fragment and parens", () => {
    const urls = [
      `${host(5173)}/a/b.html?c=d_e#f-1`,
      `http://preview-0123456789ab-5173.localhost:8080/a?b=1#c`,
      "http://localhost:5173/x",
      "https://example.com/f(1)",
    ];
    const el = html(
      urls.map((u) => `See ${u}. Bold **${u}**, quoted (${u}).`).join("\n\n"),
    );
    expect(
      [...el.querySelectorAll("a")].map((a) => a.getAttribute("href")),
    ).toEqual(urls.flatMap((u) => [u, u, u]));
  });

  it.each([
    ['{"url":"https://x.example/a","b":1}', ["https://x.example/a"]],
    ["{https://x.example/a}", ["https://x.example/a"]],
    [
      '{"a":"https://x.example/a","b":"https://y.example/b"}',
      ["https://x.example/a", "https://y.example/b"],
    ],
    ["[see {https://x.example/a}", ["https://x.example/a"]],
    ["<img src=https://x.example/a.png>", ["https://x.example/a.png"]],
  ])("ends a bare address in %s", (text, want) => {
    const el = html(text);
    expect(
      [...el.querySelectorAll("a")].map((a) => a.getAttribute("href")),
    ).toEqual(want);
    expect(texts(el, "a")).toEqual(want);
    expect(el.textContent).toBe(text);
  });

  it("takes an address in brackets whole", () => {
    const el = html("<https://x.example/a}> [t](https://x.example/b_)");
    expect(
      [...el.querySelectorAll("a")].map((a) => [
        a.getAttribute("href"),
        a.textContent,
      ]),
    ).toEqual([
      ["https://x.example/a%7D", "https://x.example/a}"],
      ["https://x.example/b_", "t"],
    ]);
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

  it("opens another listed session's preview address through that session", async () => {
    vi.stubGlobal(
      "fetch",
      vi.fn(
        async () =>
          new Response(JSON.stringify({ url: "https://t.example/" }), {
            status: 201,
          }),
      ),
    );
    const tab = { opener: {}, location: { href: "" }, close: vi.fn() };
    const open = vi.fn(() => tab);
    vi.stubGlobal("open", open);
    const OTHER = "0190a1b2-c3d4-7e5f-8a9b-ffffffffffff";
    const { container } = render(
      <SessionByShort.Provider
        value={(short) => (short === "ffffffffffff" ? OTHER : undefined)}
      >
        <PreviewProvider sessionId={ID} enabled={false}>
          <Markdown
            text={
              "https://preview-ffffffffffff-5173.example.com/app " +
              "https://preview-eeeeeeeeeeee-5173.example.com/app"
            }
          />
        </PreviewProvider>
      </SessionByShort.Provider>,
    );
    const [listed, unknown] = [...container.querySelectorAll("a")];
    expect(listed.getAttribute("rel")).toBe("noopener");
    fireEvent.click(listed);
    await act(async () => {});
    expect(String(vi.mocked(fetch).mock.calls[0][0])).toBe(
      `/api/sessions/${OTHER}/previews/5173/ticket?to=%2Fapp`,
    );
    expect(tab.location.href).toBe("https://t.example/");
    // A session that is not listed: a plain link.
    expect(unknown.getAttribute("rel")).toBe("noopener noreferrer");
    open.mockClear();
    unknown.addEventListener("click", (e) => e.preventDefault());
    fireEvent.click(unknown);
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
