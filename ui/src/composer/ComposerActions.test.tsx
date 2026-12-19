import { fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { ComposerActions, type ComposerAction } from "./ComposerActions";

const c = resources.en.composer;

const actions = (onSelect = vi.fn()): ComposerAction[] => [
  { key: "attach", icon: "image", label: "Attach images", onSelect },
  { key: "other", icon: "plus", label: "Other", onSelect: vi.fn() },
];

describe("ComposerActions", () => {
  it("opens on click; Escape closes and refocuses the button", () => {
    render(<ComposerActions actions={actions()} />);
    const button = screen.getByRole("button", { name: c.actions });
    expect(button).toHaveAttribute("aria-expanded", "false");

    fireEvent.click(button);
    const menu = screen.getByRole("menu", { name: c.actions });
    expect(button).toHaveAttribute("aria-controls", menu.id);
    const item = screen.getByRole("menuitem", { name: "Attach images" });
    expect(item).toHaveFocus();

    fireEvent.keyDown(item, { key: "Escape" });
    expect(screen.queryByRole("menu")).toBeNull();
    expect(button).toHaveFocus();
  });

  it("calls the item's onSelect on click and closes", () => {
    const onSelect = vi.fn();
    const list = actions(onSelect);
    render(<ComposerActions actions={list} />);
    fireEvent.click(screen.getByRole("button", { name: c.actions }));
    fireEvent.click(screen.getByRole("menuitem", { name: "Attach images" }));
    expect(list[1].onSelect).not.toHaveBeenCalled();
    expect(onSelect).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
  });
});
