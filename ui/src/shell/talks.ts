// The sessions whose header switch stands on the conversation. Outside React:
// a view is mounted per session (its key) and its state goes with a switch to
// another one, coming back must find the page it was left on. Kept until the
// page reloads only (owner decision).
const talking = new Set<string>();

export const talksOf = (sessionId: string): boolean => talking.has(sessionId);

export function setTalksOf(sessionId: string, talks: boolean): void {
  if (talks) talking.add(sessionId);
  else talking.delete(sessionId);
}

// forgetTalks drops what is held of a session that is gone.
export function forgetTalks(sessionId: string): void {
  talking.delete(sessionId);
}

// clearTalks forgets every session (tests).
export function clearTalks(): void {
  talking.clear();
}
