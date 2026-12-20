import { createContext } from "react";

// SpecPlans is set in a spec session's conversation: its plans stand on the
// Spec page, so their cards here are short and lead there. null: a plan shows
// in full where it was proposed.
export interface SpecPlansView {
  // A plan item's version, by its key.
  versions: ReadonlyMap<string, number>;
  // The plan the page shows.
  shown?: string;
  open: () => void;
}

export const SpecPlans = createContext<SpecPlansView | null>(null);
