// The app shell: header with session toggles, the divider, Projects and
// Settings; view switching without a router. Strings: shell namespace.
// Owner: shell and sidebar area (docs/ownership.md).
export { AgentIcon, useAgentName } from "./AgentIcon";
export { AccountContext, AuthGate, SignIn, type Account } from "./AuthGate";
export {
  BADGE_COLORS,
  badgeColor,
  projectBadge,
  type BadgeColor,
} from "./badge";
export { ProjectBadge } from "./ProjectBadge";
export { DrawerContext, MenuButton, type Drawer } from "./drawer";
export { Header, SandboxChip } from "./Header";
export { readStored, STORAGE_KEYS, writeStored } from "./storage";
export { NARROW, useMediaQuery } from "./useMediaQuery";
export { Icon, type IconName } from "./Icon";
export { Nav, type View } from "./Nav";
export { SessionView } from "./SessionView";
export { UserMenu } from "./UserMenu";
