import { render, screen } from "@testing-library/react";
import { useLayoutEffect, useRef, type ReactNode } from "react";

import { useComposerBox, useComposerFocus } from "./useComposerFocus";

function Box({ at, children }: { at?: string; children?: ReactNode }) {
  const input = useRef<HTMLTextAreaElement>(null);
  useComposerFocus(input, at);
  return (
    <>
      {children}
      <textarea ref={input} aria-label="box" />
    </>
  );
}

const box = () => document.querySelector('textarea[aria-label="box"]');

describe("useComposerFocus", () => {
  afterEach(() => vi.unstubAllGlobals());

  it("focuses the box at mount and each time the value changes", () => {
    const { rerender } = render(<Box at="shown" />);
    expect(box()).toHaveFocus();
    (box() as HTMLElement).blur();
    // The same value again: nothing.
    rerender(<Box at="shown" />);
    expect(box()).not.toHaveFocus();
    rerender(<Box at="talking" />);
    expect(box()).toHaveFocus();
  });

  it("leaves the focus alone without a value, and takes it once one comes", () => {
    const { rerender } = render(<Box />);
    expect(box()).not.toHaveFocus();
    rerender(<Box at="shown" />);
    expect(box()).toHaveFocus();
    (box() as HTMLElement).blur();
    rerender(<Box />);
    expect(box()).not.toHaveFocus();
  });

  it("waits for a box that comes after its view", () => {
    function Late({ loaded }: { loaded: boolean }) {
      const [input, ref, there] = useComposerBox();
      useComposerFocus(input, there ? "shown" : undefined);
      return loaded ? <textarea ref={ref} aria-label="box" /> : <p>Loading</p>;
    }
    const { rerender } = render(<Late loaded={false} />);
    rerender(<Late loaded />);
    expect(box()).toHaveFocus();
    // Gone and back: again.
    rerender(<Late loaded={false} />);
    rerender(<Late loaded />);
    expect(box()).toHaveFocus();
  });

  it("takes the focus from a field of a view just hidden", () => {
    const tree = (at: string | undefined, hidden: boolean) => (
      <Box at={at}>
        <section hidden={hidden}>
          <textarea aria-label="other" />
        </section>
      </Box>
    );
    const { rerender } = render(tree(undefined, false));
    const other = document.querySelector<HTMLElement>(
      'textarea[aria-label="other"]',
    )!;
    other.focus();
    // The browser has not moved the focus off the hidden field yet.
    rerender(tree("shown", true));
    expect(box()).toHaveFocus();
  });

  it("comes late to an opener's view: only from it or from nothing", () => {
    function Late({ at }: { at?: string }) {
      const input = useRef<HTMLTextAreaElement>(null);
      const opener = useRef<Element | null>(null);
      useLayoutEffect(() => {
        opener.current = document.activeElement;
      }, []);
      useComposerFocus(input, at, opener);
      return <textarea ref={input} aria-label="box" />;
    }
    const button = (name: string) => screen.getByRole("button", { name });
    render(
      <>
        <button type="button">Row</button>
        <button type="button">Other</button>
      </>,
    );
    const open = (from: () => void, then: () => void) => {
      from();
      const { rerender, unmount } = render(<Late />);
      then();
      rerender(<Late at="shown" />);
      const at = document.activeElement;
      const taken = at === box();
      unmount();
      return taken;
    };
    const row = () => button("Row").focus();
    const nothing = () => (document.activeElement as HTMLElement).blur();
    expect(open(row, () => {})).toBe(true);
    expect(open(row, nothing)).toBe(true);
    expect(open(row, () => button("Other").focus())).toBe(false);
    expect(button("Other")).toHaveFocus();
  });

  it("does not focus on a touch device", () => {
    vi.stubGlobal("matchMedia", (q: string) => ({
      matches: q === "(pointer: coarse)",
    }));
    render(<Box at="shown" />);
    expect(box()).not.toHaveFocus();
  });

  it("leaves the focus in a dialog, a menu or another field", () => {
    const { rerender } = render(
      <Box>
        <div role="dialog">
          <button type="button">Archive</button>
        </div>
        <div role="menu">
          <button type="button" role="menuitem">
            Rename
          </button>
        </div>
        <input aria-label="search" />
        <button type="button">Plain</button>
      </Box>,
    );
    const again = (at: string) =>
      rerender(
        <Box at={at}>
          <div role="dialog">
            <button type="button">Archive</button>
          </div>
          <div role="menu">
            <button type="button" role="menuitem">
              Rename
            </button>
          </div>
          <input aria-label="search" />
          <button type="button">Plain</button>
        </Box>,
      );
    const [archive, rename, plain] = [
      ...document.querySelectorAll("button"),
    ] as HTMLElement[];
    const search = document.querySelector("input") as HTMLElement;
    for (const [n, el] of [archive, rename, search].entries()) {
      el.focus();
      again(`held-${n}`);
      expect(el).toHaveFocus();
    }
    // A plain button (a sidebar row, the view switch) gives it up.
    plain.focus();
    again("free");
    expect(box()).toHaveFocus();
  });
});
