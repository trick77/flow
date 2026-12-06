import { fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { Toast } from "./Toast";

const en = resources.en.sidebar;

describe("Toast", () => {
  it("floats outside the sidebar with its Undo and close, an error as an alert", () => {
    const undo = vi.fn();
    const onDismiss = vi.fn();
    const { container, rerender } = render(
      <Toast
        notice={{ text: "Archived: Tidy seen", undo }}
        onDismiss={onDismiss}
      />,
    );
    const toast = screen.getByRole("status");
    expect(container).not.toContainElement(toast);
    expect(toast.parentElement).toBe(document.body);
    expect(toast).toHaveClass("sb-toast");
    expect(toast).toHaveTextContent("Archived: Tidy seen");
    fireEvent.click(within(toast).getByRole("button", { name: en.undo }));
    expect(undo).toHaveBeenCalled();
    fireEvent.keyDown(toast, { key: "Escape" });
    expect(onDismiss).toHaveBeenCalledTimes(1);
    fireEvent.click(within(toast).getByRole("button", { name: en.dismiss }));
    expect(onDismiss).toHaveBeenCalledTimes(2);

    rerender(
      <Toast
        notice={{ text: "That did not work.", error: true }}
        onDismiss={onDismiss}
      />,
    );
    const alert = screen.getByRole("alert");
    expect(alert).toHaveClass("is-error");
    expect(within(alert).queryByRole("button", { name: en.undo })).toBeNull();

    rerender(<Toast notice={null} onDismiss={onDismiss} />);
    expect(screen.queryByRole("alert")).toBeNull();
  });
});
