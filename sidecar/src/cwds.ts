// Where each Bash call runs: tool.started comes from the SDK stream before
// any hook, so it cannot carry the directory; the PreToolUse hook's input
// has it (cwd). The hook keeps it by tool use id and the call's
// tool.finished takes it (Translator), so the host can tell which
// repository a command merged, pushed or released in (internal/course).

import type {
  HookCallbackMatcher,
  HookInput,
} from "@anthropic-ai/claude-agent-sdk";

// MAX_CWDS bounds the calls remembered: beyond it the oldest goes (a call
// whose result never came).
export const MAX_CWDS = 256;

export class BashCwds {
  private readonly cwds = new Map<string, string>();

  // matcher notes every Bash call's cwd; it decides nothing.
  matcher(): HookCallbackMatcher {
    return {
      matcher: "Bash",
      hooks: [
        async (input, id) => {
          this.saw(input, id);
          return {};
        },
      ],
    };
  }

  saw(input: HookInput, toolUseID: string | undefined): void {
    if (input.hook_event_name !== "PreToolUse") return;
    if (input.tool_name !== "Bash") return;
    const id = toolUseID ?? input.tool_use_id;
    if (id === "" || input.cwd === "") return;
    this.cwds.delete(id);
    this.cwds.set(id, input.cwd);
    if (this.cwds.size > MAX_CWDS) {
      this.cwds.delete(this.cwds.keys().next().value as string);
    }
  }

  // take is the call's cwd, forgotten with it.
  take(toolUseID: string): string | undefined {
    const cwd = this.cwds.get(toolUseID);
    this.cwds.delete(toolUseID);
    return cwd;
  }

  clear(): void {
    this.cwds.clear();
  }
}
