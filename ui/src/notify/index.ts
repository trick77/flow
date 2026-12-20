// App-wide notices: a stack bottom right any UI part feeds through show,
// clear or notify. Strings: notify namespace (Undo, Dismiss, a failure's
// title).
export { failureNotice, showFailure } from "./failure";
export { Notifications, type Channel } from "./Notifications";
export {
  clear,
  notify,
  NOTICE_MS,
  resetNotices,
  show,
  useNotices,
  type Notice,
  type NoticeAction,
  type NoticeView,
} from "./store";
export { useOwnedSlots } from "./useOwnedSlots";
export { useSandboxNotice } from "./useSandboxNotice";
export { useSandboxUpdateNotice } from "./useSandboxUpdateNotice";
export { useStaleBuild } from "./useStaleBuild";
