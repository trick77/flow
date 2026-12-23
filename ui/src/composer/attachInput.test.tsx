import { createEvent, fireEvent, render, screen } from "@testing-library/react";
import { useRef } from "react";
import { describe, expect, it, vi } from "vitest";

import { DropOverlay, useAttachDrop } from "./attachInput";

function Harness({
  onFiles,
  canAttach = true,
  hidden = false,
  modal = false,
  row = true,
}: {
  onFiles: (files: File[]) => void;
  canAttach?: boolean;
  hidden?: boolean;
  modal?: boolean;
  row?: boolean;
}) {
  const box = useRef<HTMLTextAreaElement>(null);
  const drop = useAttachDrop(box, canAttach, onFiles);
  return (
    <>
      <nav data-testid="sidebar" />
      <section className="view" hidden={hidden}>
        {row && (
          <div data-testid="row">
            <span data-testid="nested" />
          </div>
        )}
        <textarea ref={box} />
        {drop.dragging && <DropOverlay />}
      </section>
      {modal && <div role="dialog" aria-modal="true" />}
    </>
  );
}

const file = new File(["x"], "a.png", { type: "image/png" });
const transfer = (types = ["Files"]) => ({
  dataTransfer: {
    types,
    files: types.includes("Files") ? [file] : [],
    dropEffect: "none",
  },
});
const overlay = () => document.querySelector(".comp-drop");
const at = (id: string) => screen.getByTestId(id);
// jsdom has no DragEvent: relatedTarget is set by hand. null is the window's
// edge.
const leave = (from: Element, to: Element | null) => {
  const e = createEvent.dragLeave(from, transfer());
  Object.defineProperty(e, "relatedTarget", { value: to });
  return fireEvent(from, e);
};

describe("useAttachDrop", () => {
  it("takes files dropped anywhere on the window", () => {
    const onFiles = vi.fn();
    render(<Harness onFiles={onFiles} />);
    // fireEvent answers false for a prevented event: taken.
    expect(fireEvent.dragOver(document.body, transfer())).toBe(false);
    expect(fireEvent.drop(document.body, transfer())).toBe(false);
    expect(onFiles).toHaveBeenCalledExactlyOnceWith([file]);
  });

  it("allows the copy when a guard on the window refused it first", () => {
    const guard = (e: DragEvent) => {
      e.preventDefault();
      e.dataTransfer!.dropEffect = "none";
    };
    window.addEventListener("dragover", guard);
    try {
      render(<Harness onFiles={vi.fn()} />);
      let effect: string | undefined;
      const read = (e: DragEvent) => {
        effect = e.dataTransfer!.dropEffect;
      };
      window.addEventListener("dragover", read, { once: true });
      fireEvent.dragOver(document.body, transfer());
      expect(effect).toBe("copy");
    } finally {
      window.removeEventListener("dragover", guard);
    }
  });

  it("shows the overlay until the drag leaves the window", () => {
    render(<Harness onFiles={vi.fn()} />);
    expect(fireEvent.dragEnter(at("sidebar"), transfer())).toBe(false);
    expect(overlay()?.parentElement).toBe(document.body);
    leave(at("sidebar"), null);
    expect(overlay()).toBeNull();
  });

  it("hides the overlay after the drop", () => {
    render(<Harness onFiles={vi.fn()} />);
    fireEvent.dragEnter(at("row"), transfer());
    expect(overlay()).not.toBeNull();
    fireEvent.drop(at("row"), transfer());
    expect(overlay()).toBeNull();
  });

  it("keeps the overlay while the drag moves to a nested element", () => {
    render(<Harness onFiles={vi.fn()} />);
    fireEvent.dragEnter(at("row"), transfer());
    fireEvent.dragEnter(at("nested"), transfer());
    leave(at("row"), at("nested"));
    expect(overlay()).not.toBeNull();
    leave(at("nested"), null);
    expect(overlay()).toBeNull();
  });

  it("keeps the overlay while the drag moves inside a textarea", () => {
    render(<Harness onFiles={vi.fn()} />);
    const box = screen.getByRole("textbox");
    fireEvent.dragEnter(box, transfer());
    fireEvent.dragEnter(box, transfer());
    leave(box, box);
    expect(overlay()).not.toBeNull();
  });

  it("shows the overlay once a modal closes under the drag", () => {
    const { rerender } = render(<Harness onFiles={vi.fn()} modal />);
    fireEvent.dragEnter(at("row"), transfer());
    fireEvent.dragOver(at("row"), transfer());
    expect(overlay()).toBeNull();
    rerender(<Harness onFiles={vi.fn()} />);
    fireEvent.dragOver(at("row"), transfer());
    expect(overlay()).not.toBeNull();
    leave(at("row"), null);
    expect(overlay()).toBeNull();
  });

  it("hides the overlay when the element entered last is gone", () => {
    const { rerender } = render(<Harness onFiles={vi.fn()} />);
    fireEvent.dragEnter(at("row"), transfer());
    rerender(<Harness onFiles={vi.fn()} row={false} />);
    expect(overlay()).not.toBeNull();
    leave(at("sidebar"), null);
    expect(overlay()).toBeNull();
  });

  it("ignores a drag that started in the page", () => {
    const onFiles = vi.fn();
    render(<Harness onFiles={onFiles} />);
    const ownDrag = () => {
      fireEvent.dragStart(at("nested"), transfer());
      expect(fireEvent.dragEnter(at("row"), transfer())).toBe(true);
      expect(fireEvent.dragOver(at("row"), transfer())).toBe(true);
      expect(overlay()).toBeNull();
    };
    // Dropped.
    ownDrag();
    expect(fireEvent.drop(at("row"), transfer())).toBe(true);
    expect(onFiles).not.toHaveBeenCalled();
    fireEvent.dragEnd(at("nested"), transfer());
    // Cancelled: no drop, dragend alone.
    ownDrag();
    fireEvent.dragEnd(at("nested"), transfer());

    expect(fireEvent.dragEnter(at("row"), transfer())).toBe(false);
    expect(overlay()).not.toBeNull();
    expect(fireEvent.drop(at("row"), transfer())).toBe(false);
    expect(onFiles).toHaveBeenCalledExactlyOnceWith([file]);
  });

  it("takes files after a dragged element of the page was removed", () => {
    const onFiles = vi.fn();
    const { rerender } = render(<Harness onFiles={onFiles} />);
    fireEvent.dragStart(at("nested"), transfer());
    expect(fireEvent.dragEnter(at("sidebar"), transfer())).toBe(true);
    // Its dragend never reaches the window.
    rerender(<Harness onFiles={onFiles} row={false} />);

    expect(fireEvent.dragEnter(at("sidebar"), transfer())).toBe(false);
    expect(overlay()).not.toBeNull();
    expect(fireEvent.drop(at("sidebar"), transfer())).toBe(false);
    expect(onFiles).toHaveBeenCalledExactlyOnceWith([file]);
  });

  it.each([
    ["the view is hidden", { hidden: true }],
    ["a modal is open", { modal: true }],
    ["nothing can be attached", { canAttach: false }],
  ])("takes nothing while %s", (_, props) => {
    const onFiles = vi.fn();
    render(<Harness onFiles={onFiles} {...props} />);
    expect(fireEvent.dragEnter(document.body, transfer())).toBe(true);
    expect(overlay()).toBeNull();
    expect(fireEvent.dragOver(document.body, transfer())).toBe(true);
    expect(fireEvent.drop(document.body, transfer())).toBe(true);
    expect(onFiles).not.toHaveBeenCalled();
  });

  it("leaves a text drag alone", () => {
    const onFiles = vi.fn();
    render(<Harness onFiles={onFiles} />);
    const text = () => transfer(["text/plain"]);
    expect(fireEvent.dragEnter(document.body, text())).toBe(true);
    expect(overlay()).toBeNull();
    expect(fireEvent.dragOver(document.body, text())).toBe(true);
    expect(fireEvent.drop(document.body, text())).toBe(true);
    expect(onFiles).not.toHaveBeenCalled();
  });
});
