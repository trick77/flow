// The commands Flow itself takes from a message box, offered while the box
// holds a lone "/token". They never reach the agent. What each one does with
// its text lives with the command (idea.ts); this list only names them.

// description is the composer namespace key of its line in the list.
export const SLASH_COMMANDS = [
  { name: "idea", description: "slashIdea" },
] as const satisfies readonly { name: string; description: string }[];

export type SlashCommand = (typeof SLASH_COMMANDS)[number];

// slashSuggestions is the commands a box's text could still become: only
// while it is a single unfinished "/token", so a typed message never keeps
// the list open.
export function slashSuggestions(text: string): readonly SlashCommand[] {
  if (!/^\/\S*$/.test(text)) return [];
  const query = text.slice(1).toLowerCase();
  return SLASH_COMMANDS.filter((c: SlashCommand) => c.name.startsWith(query));
}

// slashCompletion is the box's text once command is picked: every command
// takes text, so the caret waits after a space.
export function slashCompletion(command: SlashCommand): string {
  return `/${command.name} `;
}
