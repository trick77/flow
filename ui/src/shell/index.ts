// The app shell: header with session toggles; view switching without a
// router. Strings: shell namespace.
// Owner: shell and sidebar area (docs/ownership.md).
export { AgentPill, useAgentName } from "./AgentPill";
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
export { type View } from "./route";
export { Segment } from "./Segment";
export { readStored, STORAGE_KEYS, writeStored } from "./storage";
export { NARROW, useMediaQuery } from "./useMediaQuery";
export { Icon, type IconName } from "./Icon";
export { useSessionTitle } from "./sessionTitle";
export { SessionView } from "./SessionView";
export { UserMenu } from "./UserMenu";
