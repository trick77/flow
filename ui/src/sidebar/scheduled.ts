import { createContext } from "react";

// ScheduledContext holds the sessions whose last schedule snapshot was not
// empty: their rows show a clock. Only sessions opened in this tab are known
// (their stream carries the snapshot); the session list does not say.
export const ScheduledContext = createContext<ReadonlySet<string>>(new Set());
