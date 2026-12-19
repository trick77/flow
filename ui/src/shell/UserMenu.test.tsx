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

  const settingsItem = () =>
    screen
      .getAllByRole("menuitem")
      .find((item) => item.textContent === en.settings)!;

  it("dots Settings for an outdated sandbox, and says so on the avatar", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          onOpenSettings={vi.fn()}
          onOpenLogs={vi.fn()}
          settingsAlerts={[en.settingsAlert]}
        />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account).toHaveAccessibleDescription(en.settingsAlert);
    fireEvent.click(account);
    expect(
      within(settingsItem()).getByRole("img", { name: en.settingsAlert }),
    ).toBeInTheDocument();
  });

  it("puts one dot for two reasons and names both", () => {
    const hosts = "3 new unapproved hosts";
    const both = `${en.settingsAlert}, ${hosts}`;
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          onOpenSettings={vi.fn()}
          settingsAlerts={[en.settingsAlert, hosts]}
        />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account.querySelectorAll(".log-dot")).toHaveLength(1);
    expect(account).toHaveAccessibleDescription(both);
    fireEvent.click(account);
    expect(
      within(settingsItem()).getByRole("img", { name: both }),
    ).toBeInTheDocument();
  });

  it("has no dot and no description without reasons", () => {
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu onOpenSettings={vi.fn()} settingsAlerts={[]} />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account).not.toHaveAttribute("aria-describedby");
    expect(account).toHaveAccessibleDescription("");
    expect(account.querySelector(".log-dot")).toBeNull();
    fireEvent.click(account);
    expect(within(settingsItem()).queryByRole("img")).toBeNull();
  });

  it("names the reasons in the rail avatar's tooltip", () => {
    const hosts = "1 new unapproved host";
    const both = `${en.settingsAlert}, ${hosts}`;
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          compact
          onOpenSettings={vi.fn()}
          settingsAlerts={[en.settingsAlert, hosts]}
        />
      </AccountContext.Provider>,
    );
    const avatar = screen.getByRole("button", { name: "Account: owner" });
    expect(avatar).toHaveAttribute("title", `Settings: ${both}`);
    expect(avatar).toHaveAccessibleDescription(both);
    expect(avatar.querySelectorAll(".log-dot")).toHaveLength(1);
  });
});
