import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";
import { describe, expect, it } from "vitest";

function read(relative: string): string {
  return readFileSync(
    fileURLToPath(new URL(relative, import.meta.url)),
    "utf8",
  );
}

describe("version pins", () => {
  it("the image's Claude Code is the one the Claude Agent SDK was built for", () => {
    const versions = read("../../deploy/image/versions.sh");
    const pinned = /^CLAUDE_VERSION=(\S+)$/m.exec(versions)?.[1];
    expect(pinned).toBeDefined();
    // The package's exports do not include package.json, so read it from the sidecar's node_modules.
    const sdk = JSON.parse(
      read("../node_modules/@anthropic-ai/claude-agent-sdk/package.json"),
    ) as { claudeCodeVersion?: string };
    expect(sdk.claudeCodeVersion).toBe(pinned);
  });
});
