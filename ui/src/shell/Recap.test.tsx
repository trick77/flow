import { act, fireEvent, render, screen } from "@testing-library/react";

import { RecapLine, RecapNote } from "./Recap";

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
});
