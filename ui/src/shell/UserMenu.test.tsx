import { fireEvent, render, screen, within } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { AccountContext } from "./AuthGate";
import { UserMenu } from "./UserMenu";

const en = resources.en.shell;

describe("UserMenu", () => {
  it("opens Usage, marks the current page and closes the menu", () => {
    const onOpenUsage = vi.fn();
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          onOpenSettings={vi.fn()}
          onOpenUsage={onOpenUsage}
          onOpenSystem={vi.fn()}
          onOpenLogs={vi.fn()}
          systemOpen
        />
      </AccountContext.Provider>,
    );
    fireEvent.click(screen.getByRole("button", { name: "Account: owner" }));
    expect(screen.getByRole("menuitem", { name: en.system })).toHaveAttribute(
      "aria-current",
      "page",
    );
    fireEvent.click(screen.getByRole("menuitem", { name: en.usage }));
    expect(onOpenUsage).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
  });

  it("dots Settings for an outdated sandbox, and says so on the avatar", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu onOpenSettings={vi.fn()} onOpenLogs={vi.fn()} settingsAlert />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account).toHaveAccessibleDescription(en.settingsAlert);
    fireEvent.click(account);
    const settings = screen
      .getAllByRole("menuitem")
      .find((item) => item.textContent === en.settings);
    expect(
      within(settings!).getByRole("img", { name: en.settingsAlert }),
    ).toBeInTheDocument();
  });
});
