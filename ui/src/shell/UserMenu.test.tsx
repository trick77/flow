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

  it("counts the new hosts on Network, each item with its own reason only", () => {
    const hosts = "1'200 new hosts on Network";
    const onOpenNetwork = vi.fn();
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          onOpenNetwork={onOpenNetwork}
          networkUnseen={1200}
          onOpenSettings={vi.fn()}
          settingsAlerts={[en.settingsAlert]}
        />
      </AccountContext.Provider>,
    );
    const account = screen.getByRole("button", { name: "Account: owner" });
    expect(account.querySelectorAll(".log-dot")).toHaveLength(1);
    expect(account).toHaveAccessibleDescription(
      `${hosts}, ${en.settingsAlert}`,
    );
    fireEvent.click(account);
    expect(
      within(settingsItem()).getByRole("img", { name: en.settingsAlert }),
    ).toBeInTheDocument();
    const network = screen.getByRole("menuitem", { name: /^Network/ });
    expect(within(network).getByRole("img", { name: hosts })).toHaveTextContent(
      "1'200",
    );
    fireEvent.click(network);
    expect(onOpenNetwork).toHaveBeenCalledTimes(1);
    expect(screen.queryByRole("menu")).toBeNull();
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

  it("opens the menu from the rail's avatar, its tooltip with the reasons", () => {
    const both = `1 new host on Network, ${en.settingsAlert}`;
    const onOpenSettings = vi.fn();
    render(
      <AccountContext.Provider value={{ name: "owner", signOut: vi.fn() }}>
        <UserMenu
          compact
          onOpenNetwork={vi.fn()}
          networkUnseen={1}
          onOpenSettings={onOpenSettings}
          settingsAlerts={[en.settingsAlert]}
        />
      </AccountContext.Provider>,
    );
    const avatar = screen.getByRole("button", { name: "Account: owner" });
    expect(avatar).toHaveAttribute("title", both);
    expect(avatar.querySelectorAll(".log-dot")).toHaveLength(1);
    fireEvent.click(avatar);
    expect(onOpenSettings).not.toHaveBeenCalled();
    expect(
      screen.getByRole("menuitem", { name: /^Network/ }),
    ).toBeInTheDocument();
    fireEvent.click(settingsItem());
    expect(onOpenSettings).toHaveBeenCalledTimes(1);
  });
});
