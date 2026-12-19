import { fireEvent, render, screen } from "@testing-library/react";
import { useState } from "react";

import { useModal } from "./useModal";

function Dialog({ onClose }: { onClose: () => void }) {
  const { dialog, first, onKeyDown, scrim } = useModal(onClose);
  return (
    <div {...scrim}>
      <div ref={dialog} role="dialog" tabIndex={-1} onKeyDown={onKeyDown}>
        <button type="button">one</button>
        <button type="button" tabIndex={-1}>
          skipped
        </button>
        <button type="button" ref={first}>
          two
        </button>
        <div role="menu">
          <button type="button">item</button>
        </div>
        <button type="button">last</button>
      </div>
    </div>
  );
}

function Page() {
  const [open, setOpen] = useState(false);
  return (
    <>
      <button type="button" onClick={() => setOpen(true)}>
        open
      </button>
      {open && <Dialog onClose={() => setOpen(false)} />}
    </>
  );
}

const button = (name: string) => screen.getByRole("button", { name });

function open() {
  render(<Page />);
  button("open").focus();
  fireEvent.click(button("open"));
}

describe("useModal", () => {
  it("takes the focus and gives it back on Escape, not on one an input method takes", () => {
    open();
    expect(button("two")).toHaveFocus();
    fireEvent.keyDown(button("two"), { key: "Escape", keyCode: 229 });
    expect(screen.getByRole("dialog")).toBeInTheDocument();
    fireEvent.keyDown(button("two"), { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
    expect(button("open")).toHaveFocus();
  });

  it("keeps Tab inside, leaving a menu's own to the browser", () => {
    open();
    const tab = (shiftKey = false) =>
      fireEvent.keyDown(document.activeElement!, { key: "Tab", shiftKey });
    tab(true);
    expect(button("one")).toHaveFocus();
    tab(true);
    expect(button("last")).toHaveFocus();
    tab();
    expect(button("one")).toHaveFocus();
    button("item").focus();
    expect(tab()).toBe(true);
    expect(button("item")).toHaveFocus();
  });

  it("hears the keys with the focus dropped to the page", () => {
    open();
    button("two").blur();
    fireEvent.keyDown(document.body, { key: "Tab" });
    expect(button("one")).toHaveFocus();
    button("one").blur();
    fireEvent.keyDown(document.body, { key: "Escape" });
    expect(screen.queryByRole("dialog")).toBeNull();
  });
});
