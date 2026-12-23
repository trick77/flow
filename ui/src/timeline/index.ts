// The conversation timeline: folds an event stream (src/contract) into
// messages, activity folds, cards and dividers. Strings: timeline namespace.
// Owner: timeline area (docs/ownership.md).
export {
  foldEvents,
  hostGone,
  type Folded,
  type QueuedMessage,
  type TimelineItem,
} from "./fold";
export { ScheduleBar } from "./ScheduleBar";
export { cancelWarm, forgetSession, warmSession } from "./sessionStreams";
export { emptyStream, reduceStream, type StreamState } from "./state";
export { Timeline, waitingItems, waits } from "./Timeline";
export { useSessionStream } from "./useSessionStream";
