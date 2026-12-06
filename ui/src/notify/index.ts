// App-wide notices: a stack bottom right any UI part feeds through show,
// clear or notify. Strings: sidebar namespace (Undo, dismiss).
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
export { useSandboxNotice } from "./useSandboxNotice";
