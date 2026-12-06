import { fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { ComposerActions, type ComposerAction } from "./ComposerActions";

const c = resources.en.composer;

const actions = (onSelect = vi.fn(), disabled = false): ComposerAction[] => [
  { key: "attach", icon: "image", label: "Attach images", onSelect },
  {
    key: "other",
    icon: "plus",
    label: "Other",
    disabled,
    onSelect: vi.fn(),
  },
];

describe("ComposerActions", () => {
  it("renders nothing without actions", () => {
    const { container } = render(<ComposerActions actions={[]} />);
    expect(container).toBeEmptyDOMElement();
  });

  it("opens on click; Escape closes and refocuses the button", () => {
    render(<ComposerActions actions={actions()} />);
    const button = screen.getByRole("button", { name: c.actions });
    expect(button).toHaveAttribute("aria-haspopup", "menu");
    expect(button).toHaveAttribute("aria-expanded", "false");
    expect(button).not.toHaveAttribute("aria-controls");

    fireEvent.click(button);
    const menu = screen.getByRole("menu", { name: c.actions });
    expect(button).toHaveAttribute("aria-expanded", "true");
    expect(button).toHaveAttribute("aria-controls", menu.id);
    const item = screen.getByRole("menuitem", { name: "Attach images" });
    expect(item).toHaveFocus();

    fireEvent.keyDown(item, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(button).toHaveFocus();
  });

  it("opens on ArrowDown from the closed button", () => {
    render(<ComposerActions actions={actions()} />);
    const button = screen.getByRole("button", { name: c.actions });
    fireEvent.keyDown(button, { key: "ArrowDown" });
    expect(screen.getByRole("menu")).toBeInTheDocument();
  });

  it("calls an item's onSelect on click and closes", () => {
    const onSelect = vi.fn();
    render(<ComposerActions actions={actions(onSelect)} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Attach images" }));
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("does not call a disabled item's onSelect", () => {
    const list = actions(vi.fn(), true);
    render(<ComposerActions actions={list} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    const item = screen.getByRole("menuitem", { name: "Other" });
    expect(item).toBeDisabled();
    fireEvent.click(item);
    expect(list[1].onSelect).not.toHaveBeenCalled();
    expect(screen.getByRole("menu")).toBeInTheDocument();
  });

  it("closes when its actions go and does not come back open", () => {
    const list = actions();
    const { rerender } = render(<ComposerActions actions={list} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    expect(screen.getByRole("menu")).toBeInTheDocument();
    rerender(<ComposerActions actions={[]} />);
    rerender(<ComposerActions actions={list} />);
    expect(screen.queryByRole("menu")).toBeNull();
    expect(screen.getByRole("button", { name: c.actions })).toHaveAttribute(
      "aria-expanded",
      "false",
    );
  });

  it("closes when disabled while open", () => {
    const list = actions();
    const { rerender } = render(<ComposerActions actions={list} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    rerender(<ComposerActions actions={list} disabled />);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("keeps the focus on a mousedown in the menu", () => {
    render(<ComposerActions actions={actions()} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    const menu = screen.getByRole("menu");
    expect(fireEvent.mouseDown(menu)).toBe(false);
    const item = screen.getByRole("menuitem", { name: "Attach images" });
    fireEvent.keyDown(item, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("skips a disabled item with the arrows", () => {
    const list: ComposerAction[] = [
      { key: "a", icon: "image", label: "A", onSelect: vi.fn() },
      {
        key: "b",
        icon: "image",
        label: "B",
        disabled: true,
        onSelect: vi.fn(),
      },
      { key: "c", icon: "image", label: "C", onSelect: vi.fn() },
    ];
    render(<ComposerActions actions={list} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    const a = screen.getByRole("menuitem", { name: "A" });
    expect(a).toHaveFocus();
    fireEvent.keyDown(a, { key: "ArrowDown" });
    expect(screen.getByRole("menuitem", { name: "C" })).toHaveFocus();
  });

  it("disables the button", () => {
    render(<ComposerActions actions={actions()} disabled />);
    expect(screen.getByRole("button", { name: c.actions })).toBeDisabled();
  });
});
