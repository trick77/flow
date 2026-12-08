// The session sidebar: grouping by status or project, started sessions
// folded under their parent, search, the rail. Strings: sidebar namespace.
// Owner: shell and sidebar area (docs/ownership.md).
export { lastUse, orderSessions, sectionOf } from "./group";
export { Sidebar } from "./Sidebar";
export { useGrouping } from "./useGrouping";
export { useSessionActions } from "./useSessionActions";
export {
  useSessions,
  type SessionPatch,
  type SessionsState,
} from "./useSessions";
