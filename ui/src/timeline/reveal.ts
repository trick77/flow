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

// ShownCall is the row key of the call asked for, for as long as the ask
// stands (the slip says "shown" as long): the timeline's own RevealContext
// lets go of the ask once its row is in view, the mark on the row stays.
export const ShownCall = createContext<string | undefined>(undefined);

export const useShownCall = () => useContext(ShownCall);

// OpenUnit shows a build at the call of a unit it ran as a subagent, as the
// unit's line in the sidebar does (build's id, unit's id); null (no
// provider): the unit opens nothing.
export const OpenUnit = createContext<
  ((sessionId: string, unitId: string) => void) | null
>(null);
