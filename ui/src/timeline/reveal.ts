import { createContext, useContext } from "react";

// Reveal asks a session's timeline to bring one tool call into view: the
// call of a unit picked on its line in the sidebar. n counts the asks, so
// the same call can be asked for again after the owner moved on.
export interface Reveal {
  toolId: string;
  n: number;
}

// revealKey is the key of the row a reveal names (fold.ts keys a call's row
// by its tool id).
export const revealKey = (r: Reveal) => `tool:${r.toolId}`;

export const RevealContext = createContext<Reveal | undefined>(undefined);

export const useRevealAsk = () => useContext(RevealContext);
