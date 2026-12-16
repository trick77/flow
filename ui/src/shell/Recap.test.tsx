import { act, fireEvent, render, screen } from "@testing-library/react";

import { clamped, RecapLine, RecapNote } from "./Recap";

describe("the recap", () => {
  it("renders nothing without a recap", () => {
    const { container } = render(
      <>
        <RecapLine recap={{}} />
        <RecapNote recap={{}} />
      </>,
    );
    expect(container).toBeEmptyDOMElement();
  });

  it("opens its panel when the sandbox goes down and keeps it open when it comes back", () => {
    const { rerender } = render(<RecapLine recap={{ text: "Gate green." }} />);
    expect(screen.queryByRole("region")).toBeNull();
    rerender(<RecapLine recap={{ text: "Gate green.", pinned: true }} />);
    expect(screen.getByRole("region", { name: "Recap" })).toHaveClass("inline");
    rerender(<RecapLine recap={{ text: "Gate green.", pinned: false }} />);
    const panel = screen.getByRole("region", { name: "Recap" });
    expect(panel).not.toHaveClass("inline");
    // Floating again: a click outside closes it.
    fireEvent.mouseDown(document.body);
    expect(screen.queryByRole("region")).toBeNull();
  });
});

describe("the recap note", () => {
  const LONG = "Both units are done; the review found nine points.";
  const SHORT = "Gate green.";
  // jsdom has no layout and no ResizeObserver: the paragraph's heights are
  // set by hand, a resize is reported by hand.
  let live: Set<() => void>;
  beforeEach(() => {
    live = new Set();
    vi.stubGlobal(
      "ResizeObserver",
      class {
        private readonly fire: () => void;
        constructor(cb: () => void) {
          this.fire = () => cb();
        }
        observe() {
          live.add(this.fire);
        }
        disconnect() {
          live.delete(this.fire);
        }
      },
    );
  });
  afterEach(() => {
    vi.unstubAllGlobals();
  });
  const size = (text: string, full: number, shown: number) => {
    const p = screen.getByText(text);
    Object.defineProperty(p, "scrollHeight", {
      value: full,
      configurable: true,
    });
    Object.defineProperty(p, "clientHeight", {
      value: shown,
      configurable: true,
    });
  };
  const resize = () =>
    act(() => {
      for (const fire of live) fire();
    });
  const more = () =>
    screen.queryByRole("button", { name: /^Show (more|less)/ });

  it("offers Show more only while the text is clamped, measured again on a resize or a new text", () => {
    const { rerender } = render(<RecapNote recap={{ text: LONG }} />);
    expect(more()).toBeNull();
    size(LONG, 80, 80);
    resize();
    expect(more()).toBeNull();
    size(LONG, 200, 80);
    resize();
    expect(more()).toHaveTextContent("Show more");
    expect(more()).toHaveAttribute("aria-expanded", "false");
    // Hidden (a narrow pane): no height, the last answer stands.
    size(LONG, 0, 0);
    resize();
    expect(more()).toBeInTheDocument();
    // A new text that fits takes the control away.
    size(LONG, 60, 60);
    rerender(<RecapNote recap={{ text: SHORT }} />);
    expect(screen.getByText(SHORT)).toBeInTheDocument();
    expect(more()).toBeNull();
  });

  it("opens and closes the whole text, the control outside the text's scroller", () => {
    render(<RecapNote recap={{ text: LONG, at: "2026-12-15T07:31:00Z" }} />);
    size(LONG, 200, 80);
    resize();
    const text = screen.getByText(LONG);
    const button = more() as HTMLElement;
    expect(text).toHaveClass("clamp");
    expect(button).toHaveAttribute("aria-controls", text.id);
    expect(button.closest(".recap-note-in")).toBeNull();
    fireEvent.click(button);
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(button).toHaveTextContent("Show less");
    expect(text).not.toHaveClass("clamp");
    expect(screen.getByRole("complementary", { name: "Recap" })).toHaveClass(
      "open",
    );
    fireEvent.click(button);
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(button).toHaveTextContent("Show more");
    expect(text).toHaveClass("clamp");
  });

  it("starts closed on another session's page", () => {
    // SessionView is mounted with key={session.id} (App.tsx): a switch
    // mounts the note afresh.
    const { rerender } = render(<RecapNote key="a" recap={{ text: LONG }} />);
    size(LONG, 200, 80);
    resize();
    fireEvent.click(more() as HTMLElement);
    expect(more()).toHaveAttribute("aria-expanded", "true");
    rerender(<RecapNote key="b" recap={{ text: LONG }} />);
    size(LONG, 200, 80);
    resize();
    expect(more()).toHaveAttribute("aria-expanded", "false");
    expect(screen.getByText(LONG)).toHaveClass("clamp");
  });

  it("opens when the sandbox goes down", () => {
    const { rerender } = render(<RecapNote recap={{ text: LONG }} />);
    expect(screen.getByText(LONG)).toHaveClass("clamp");
    rerender(<RecapNote recap={{ text: LONG, pinned: true }} />);
    expect(screen.getByText(LONG)).not.toHaveClass("clamp");
  });

  const LONGER = "Merged; the release runs in CI, the deploy waits for it.";

  it("closes again on a new text, after the owner opened it", () => {
    const { rerender } = render(<RecapNote recap={{ text: LONG }} />);
    size(LONG, 200, 80);
    resize();
    fireEvent.click(more() as HTMLElement);
    expect(screen.getByText(LONG)).not.toHaveClass("clamp");
    // A short text: no control, and the note is closed under it.
    size(LONG, 60, 60);
    rerender(<RecapNote recap={{ text: SHORT }} />);
    expect(more()).toBeNull();
    expect(screen.getByText(SHORT)).toHaveClass("clamp");
    // The next long one arrives closed, with Show more.
    size(SHORT, 200, 80);
    rerender(<RecapNote recap={{ text: LONGER }} />);
    expect(screen.getByText(LONGER)).toHaveClass("clamp");
    expect(more()).toHaveTextContent("Show more");
    expect(more()).toHaveAttribute("aria-expanded", "false");
  });

  it("closes on a new text once the sandbox is back, stays open while it is down", () => {
    const { rerender } = render(
      <RecapNote recap={{ text: LONG, pinned: true }} />,
    );
    size(LONG, 200, 200);
    // Pinned: open across a new text.
    rerender(<RecapNote recap={{ text: LONGER, pinned: true }} />);
    expect(screen.getByText(LONGER)).not.toHaveClass("clamp");
    expect(screen.getByRole("complementary")).toHaveClass("open");
    // Back up: still open on the same text.
    rerender(<RecapNote recap={{ text: LONGER, pinned: false }} />);
    expect(screen.getByText(LONGER)).not.toHaveClass("clamp");
    // A new text closes it.
    size(LONGER, 200, 80);
    rerender(<RecapNote recap={{ text: LONG, pinned: false }} />);
    expect(screen.getByText(LONG)).toHaveClass("clamp");
    expect(more()).toHaveTextContent("Show more");
  });

  it("measures the open text against the closed note's lines, four or what the column sets", () => {
    const p = document.createElement("p");
    p.style.lineHeight = "20px";
    Object.defineProperty(p, "clientHeight", { value: 40, configurable: true });
    document.body.append(p);
    // Two lines: within four, past the short column's one.
    expect(clamped(p)).toBe(false);
    p.style.setProperty("--recap-lines", "1");
    expect(clamped(p)).toBe(true);
    p.remove();
  });

  describe("measured again when fonts load", () => {
    let fonts: EventTarget & { ready: Promise<unknown> };
    let ready: () => void;
    beforeEach(() => {
      fonts = Object.assign(new EventTarget(), {
        ready: new Promise<void>((res) => {
          ready = res;
        }),
      });
      Object.defineProperty(document, "fonts", {
        value: fonts,
        configurable: true,
      });
    });
    afterEach(() => {
      delete (document as { fonts?: unknown }).fonts;
    });

    it("when the fonts are ready and on each loadingdone, until unmounted", async () => {
      const { unmount } = render(<RecapNote recap={{ text: LONG }} />);
      size(LONG, 80, 80);
      resize();
      expect(more()).toBeNull();
      // A swap rewraps the clamped text, its box keeps its height: no resize.
      size(LONG, 100, 80);
      await act(async () => {
        ready();
        await fonts.ready;
      });
      expect(more()).toHaveTextContent("Show more");
      // A later font load rewraps it back into four lines.
      size(LONG, 80, 80);
      act(() => {
        fonts.dispatchEvent(new Event("loadingdone"));
      });
      expect(more()).toBeNull();
      const remove = vi.spyOn(fonts, "removeEventListener");
      unmount();
      expect(remove).toHaveBeenCalledWith("loadingdone", expect.any(Function));
    });
  });
});
