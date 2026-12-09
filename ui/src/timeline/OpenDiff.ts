import { createContext } from "react";

// OpenDiff opens the review panel on a repository, given by its name as a
// files card carries it, and gives the card (its button) the focus back on
// close; null (no provider, a view without the panel): the card opens
// nothing.
export const OpenDiff = createContext<
  ((repo: string, card: HTMLElement) => void) | null
>(null);
