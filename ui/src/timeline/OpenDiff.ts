import { createContext } from "react";

// OpenDiff opens the review panel on a repository, given by its name as a
// files card carries it; null (no provider, a view without the panel): the
// card opens nothing.
export const OpenDiff = createContext<((repo: string) => void) | null>(null);
