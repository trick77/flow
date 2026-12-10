import { fireEvent, render, screen, within } from "@testing-library/react";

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

  it("dots Settings, not Log, for an outdated sandbox, and says so on the avatar", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu onOpenSettings={vi.fn()} onOpenLogs={vi.fn()} settingsAlert />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account).toHaveAccessibleDescription(en.settingsAlert);
    fireEvent.click(account);
    const [settings, log] = ["settings", "log"].map((key) =>
      screen
        .getAllByRole("menuitem")
        .find((item) => item.textContent === en[key as "settings" | "log"]),
    );
    expect(
      within(settings!).getByRole("img", { name: en.settingsAlert }),
    ).toBeInTheDocument();
    expect(within(log!).queryByRole("img")).toBeNull();
  });

  it("names both reasons when the log has unseen warnings too", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          onOpenSettings={vi.fn()}
          onOpenLogs={vi.fn()}
          settingsAlert
          logUnseen
        />
      </AccountContext.Provider>,
    );
    expect(
      screen.getByRole("button", { name: "Account: owner" }),
    ).toHaveAccessibleDescription(`${en.settingsAlert}, ${en.logUnseen}`);
  });

  it("dots the rail's avatar for an outdated sandbox", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu compact onOpenSettings={vi.fn()} settingsAlert />
      </AccountContext.Provider>,
    );
    expect(
      screen.getByRole("button", { name: "Account: owner" }),
    ).toHaveAccessibleDescription(en.settingsAlert);
  });
});
