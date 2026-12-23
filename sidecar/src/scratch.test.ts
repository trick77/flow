// scratchWrite: which writes of a spec session need no click, judged by where
// they land.

import {
  mkdirSync,
  mkdtempSync,
  realpathSync,
  rmSync,
  symlinkSync,
} from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { afterEach, beforeEach, describe, expect, it } from "vitest";

import { scratchWrite, type StartSpec } from "./options.js";

let root: string;
let session: string;
let scratch: string;
beforeEach(() => {
  root = realpathSync(mkdtempSync(join(tmpdir(), "scratch-")));
  // Named after the title, not the session's id (layout.SessionDir).
  session = join(root, ".sessions", "login-page");
  scratch = join(session, ".scratch");
  mkdirSync(join(scratch, "mock"), { recursive: true });
  mkdirSync(join(session, "repo"));
});
afterEach(() => {
  rmSync(root, { recursive: true });
});

const spec = (over: Partial<StartSpec> = {}): StartSpec =>
  ({
    sessionId: "s1",
    cwd: join(session, "repo"),
    specSession: true,
    additionalDirectories: [join(root, ".history"), scratch],
    ...over,
  }) as StartSpec;

const writes = (path: string, over?: Partial<StartSpec>, tool = "Write") =>
  scratchWrite(spec(over), tool, { file_path: path });

describe("scratchWrite", () => {
  it("takes a file below the scratch directory", () => {
    expect(writes(join(scratch, "a.md"))).toBe(true);
    expect(writes(join(scratch, "new", "a.md"))).toBe(true);
    expect(writes(join(scratch, "a.md"), {}, "Edit")).toBe(true);
    expect(writes(join(scratch, "a.md"), {}, "MultiEdit")).toBe(true);
  });

  it("finds it below the working directory of a session without its own worktree", () => {
    const over = { cwd: session, additionalDirectories: [] };
    expect(writes(join(scratch, "a.md"), over)).toBe(true);
    // A worktree's own .scratch is the repository's.
    const repo = { additionalDirectories: [] };
    mkdirSync(join(session, "repo", ".scratch"));
    expect(writes(join(session, "repo", ".scratch", "a.md"), repo)).toBe(false);
  });

  it("leaves the mocks, spec.md and everything outside to the owner", () => {
    symlinkSync(join(scratch, "mock"), join(scratch, "m"));
    symlinkSync(join(session, "repo"), join(scratch, "out"));
    symlinkSync(join(session, "repo", "new.md"), join(scratch, "dangling"));
    for (const p of [
      scratch,
      join(scratch, "mock", "a.html"),
      join(scratch, "spec.md"),
      join(scratch, "m", "a.html"),
      join(scratch, "out", "a.md"),
      join(scratch, "dangling"),
      `${scratch}/../repo/a.md`,
      join(session, "repo", "a.md"),
      ".scratch/a.md",
    ]) {
      expect(writes(p), p).toBe(false);
    }
  });

  it("takes no other tool, no other session and no link in the directory's place", () => {
    const file = join(scratch, "a.md");
    expect(writes(file, {}, "Bash")).toBe(false);
    expect(writes(file, { specSession: false })).toBe(false);
    rmSync(scratch, { recursive: true });
    symlinkSync(join(session, "repo"), scratch);
    expect(writes(file)).toBe(false);
  });
});
