import { fireEvent, render, screen } from "@testing-library/react";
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
    fireEvent.dragLeave(at("sidebar"), transfer());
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
    fireEvent.dragLeave(at("row"), transfer());
    expect(overlay()).not.toBeNull();
    fireEvent.dragLeave(at("nested"), transfer());
    expect(overlay()).toBeNull();
  });

  it("hides the overlay when the element entered last is gone", () => {
    const { rerender } = render(<Harness onFiles={vi.fn()} />);
    fireEvent.dragEnter(at("row"), transfer());
    rerender(<Harness onFiles={vi.fn()} row={false} />);
    expect(overlay()).not.toBeNull();
    fireEvent.dragLeave(at("sidebar"), transfer());
    expect(overlay()).toBeNull();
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
