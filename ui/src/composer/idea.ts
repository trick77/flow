// "/idea …" (or "/idee …") typed into a message box keeps the rest as an idea
// for the project instead of sending it to the agent. The only place that
// knows the prefix.
const PREFIX = /^\/ide[ae](?:\s+|$)/i;

// isIdeaDraft says the text is meant as an idea, with or without its text
// yet: such a draft never goes to the agent.
export function isIdeaDraft(text: string): boolean {
  return PREFIX.test(text.trimStart());
}

// ideaText is the idea in an idea draft; null for any other text and for the
// bare prefix.
export function ideaText(text: string): string | null {
  const draft = text.trim();
  const prefix = PREFIX.exec(draft);
  if (!prefix) return null;
  const idea = draft.slice(prefix[0].length).trim();
  return idea === "" ? null : idea;
}
