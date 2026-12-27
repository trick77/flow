import { useContext, useId } from "react";
import { useTranslation } from "react-i18next";

import { formatNumber } from "../i18n/format";
import { AccountContext } from "./AuthGate";
import { Icon } from "./Icon";
import { useMenu } from "./useMenu";

// initials are the avatar's letters: the first letter of the name's first two
// words ("Jan Saner" → "JS"), one for a one-word name. Words that do not start
// with a letter or digit are skipped ("Jan (admin)" → "J", "Jan - Ops" →
// "JO"), unless no word does: an emoji-only name still shows something.
function initials(name: string): string {
  const words = name.trim().split(/\s+/);
  const named = words.filter((w) => /^[\p{L}\p{N}]/u.test(w));
  return (named.length > 0 ? named : words)
    .slice(0, 2)
    .map((part) => [...part][0] ?? "")
    .join("")
    .toLocaleUpperCase("en-CH");
}

const noAlerts: readonly string[] = [];

// Globe is the Network item's icon.
function Globe() {
  return (
    <svg className="i" viewBox="0 0 24 24" aria-hidden="true" focusable="false">
      <circle cx="12" cy="12" r="8.5" />
      <path d="M3.5 12h17M12 3.5c2.7 2.9 2.7 14.1 0 17M12 3.5c-2.7 2.9-2.7 14.1 0 17" />
    </svg>
  );
}

// UserMenu is the sidebar's foot: the owner's avatar, name and plan, and a
// menu with Projects, Network, Settings, Usage, System, the server's log page
// and sign-out. projectsOpen, networkOpen, settingsOpen, usageOpen, systemOpen
// and logsOpen mark the item of the page shown. networkUnseen, the hosts new
// on the network page, stands as a count on Network; settingsAlerts, the
// reasons Settings needs a look (already translated: the sandbox is
// outdated), put a dot on Settings. Either dots the avatar, so it shows with
// the menu closed. The account button keeps its name and gets all reasons as
// its description. In the rail (compact) only the avatar shows; it opens the
// same menu beside the rail, its tooltip names the reasons, and it is marked
// while Network or Settings shows (the other pages have icons of their own
// there). Renders nothing outside AuthGate.
export function UserMenu({
  onOpenProjects,
  onOpenNetwork,
  onOpenSettings,
  onOpenUsage,
  onOpenSystem,
  onOpenLogs,
  projectsOpen = false,
  networkOpen = false,
  networkUnseen = 0,
  settingsOpen = false,
  usageOpen = false,
  systemOpen = false,
  logsOpen = false,
  settingsAlerts = noAlerts,
  compact = false,
}: {
  onOpenProjects?: () => void;
  onOpenSettings?: () => void;
  onOpenUsage?: () => void;
  onOpenSystem?: () => void;
  onOpenLogs?: () => void;
  projectsOpen?: boolean;
  onOpenNetwork?: () => void;
  networkOpen?: boolean;
  networkUnseen?: number;
  settingsOpen?: boolean;
  usageOpen?: boolean;
  systemOpen?: boolean;
  logsOpen?: boolean;
  settingsAlerts?: readonly string[];
  compact?: boolean;
}) {
  const account = useContext(AccountContext);
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, button, onKeyDown } = useMenu();
  const unseenId = useId();

  if (!account) return null;
  const name = account.name;
  const alert = settingsAlerts.length > 0 && onOpenSettings !== undefined;
  const reasons = settingsAlerts.join(", ");
  const newHosts =
    networkUnseen > 0 && onOpenNetwork !== undefined
      ? t("networkUnseen", {
          count: networkUnseen,
          n: formatNumber(networkUnseen),
        })
      : undefined;
  // Everything the avatar's dot stands for.
  const why = [...(newHosts ? [newHosts] : []), ...(alert ? [reasons] : [])];
  const dotted = why.length > 0;

  return (
    <div
      className={compact ? "rail-col rail-foot user-wrap" : "sb-foot user-wrap"}
      ref={wrap}
      onKeyDown={onKeyDown}
    >
      <button
        ref={button}
        className={compact ? "avatar" : "user-btn"}
        type="button"
        aria-haspopup="menu"
        aria-expanded={open}
        aria-label={t("account", { name })}
        aria-describedby={dotted ? unseenId : undefined}
        aria-current={
          compact && (settingsOpen || networkOpen) ? "page" : undefined
        }
        title={
          compact
            ? dotted
              ? why.join(", ")
              : t("account", { name })
            : undefined
        }
        onClick={() => setOpen((o) => !o)}
      >
        {compact ? (
          <>
            {initials(name)}
            {dotted && <span className="log-dot" aria-hidden="true" />}
          </>
        ) : (
          <>
            <span className="avatar" aria-hidden="true">
              {initials(name)}
              {dotted && <span className="log-dot" />}
            </span>
            <span className="user-meta">
              <span className="nm">{name}</span>
              <span className="sub">{t("plan")}</span>
            </span>
            <Icon name="chevUpDown" />
          </>
        )}
      </button>
      {dotted && (
        <span id={unseenId} className="sr-only">
          {why.join(", ")}
        </span>
      )}
      {open && (
        <div className="pop user-pop" role="menu" ref={menu}>
          {onOpenProjects && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={projectsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenProjects();
              }}
            >
              <Icon name="folder" />
              <span className="grow">{t("projects")}</span>
            </button>
          )}
          {onOpenNetwork && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={networkOpen ? "page" : undefined}
              title={newHosts}
              onClick={() => {
                setOpen(false);
                onOpenNetwork();
              }}
            >
              <Globe />
              <span className="grow">{t("network")}</span>
              {newHosts && (
                <span className="nav-count" role="img" aria-label={newHosts}>
                  {formatNumber(networkUnseen)}
                </span>
              )}
            </button>
          )}
          {onOpenSettings && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={settingsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenSettings();
              }}
            >
              <Icon name="sliders" />
              <span className="grow">{t("settings")}</span>
              {alert && (
                <span className="log-dot" role="img" aria-label={reasons} />
              )}
            </button>
          )}
          {onOpenUsage && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={usageOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenUsage();
              }}
            >
              <Icon name="usage" />
              <span className="grow">{t("usage")}</span>
            </button>
          )}
          {onOpenSystem && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={systemOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenSystem();
              }}
            >
              <Icon name="system" />
              <span className="grow">{t("system")}</span>
            </button>
          )}
          {onOpenLogs && (
            <button
              className="opt"
              type="button"
              role="menuitem"
              aria-current={logsOpen ? "page" : undefined}
              onClick={() => {
                setOpen(false);
                onOpenLogs();
              }}
            >
              <Icon name="list" />
              <span className="grow">{t("log")}</span>
            </button>
          )}
          {(onOpenProjects ||
            onOpenNetwork ||
            onOpenSettings ||
            onOpenUsage ||
            onOpenSystem ||
            onOpenLogs) && <div className="pop-sep" role="separator" />}
          <button
            className="opt"
            type="button"
            role="menuitem"
            onClick={() => {
              setOpen(false);
              account.signOut();
            }}
          >
            <Icon name="signout" />
            <span className="grow">{t("signOut")}</span>
          </button>
        </div>
      )}
    </div>
  );
}
