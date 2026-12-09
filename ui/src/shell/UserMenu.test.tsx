import { fireEvent, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { AccountContext } from "./AuthGate";
import { UserMenu } from "./UserMenu";

const en = resources.en.shell;

function menu(over: { usageOpen?: boolean; onOpenUsage?: () => void } = {}) {
  const onOpenUsage = over.onOpenUsage ?? vi.fn();
  render(
    <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
      <UserMenu
        onOpenSettings={vi.fn()}
        onOpenUsage={onOpenUsage}
        onOpenLogs={vi.fn()}
        usageOpen={over.usageOpen}
      />
    </AccountContext.Provider>,
  );
  fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
  return onOpenUsage;
}

describe("UserMenu", () => {
  it("puts Usage between Settings and Log and opens it", () => {
    const onOpenUsage = menu();
    const items = screen.getAllByRole("menuitem");
    expect(items.map((item) => item.textContent)).toEqual([
      en.settings,
      en.usage,
      en.log,
      en.signOut,
    ]);
    fireEvent.click(screen.getByRole("menuitem", { name: en.usage }));
    expect(onOpenUsage).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("marks Usage as the current page", () => {
    menu({ usageOpen: true });
    expect(screen.getByRole("menuitem", { name: en.usage })).toHaveAttribute(
      "aria-current",
      "page",
    );
    expect(screen.getByRole("menuitem", { name: en.log })).not.toHaveAttribute(
      "aria-current",
    );
  });
});
