import { readFileSync } from "node:fs";
import { fileURLToPath } from "node:url";

import { describe, expect, it } from "vitest";

import {
  COMMAND_KINDS,
  EPHEMERAL_EVENT_KINDS,
  EVENT_KINDS,
  SIDECAR_COMMAND_KINDS,
  type TypedEvent,
} from "./contract/events.gen.js";
import { decodeCommand } from "./events.js";
import { parseLine } from "./stdio.js";

// The shared golden fixtures (contract/fixtures), as the Go and UI suites read
// them.
function fixture(name: string): string[] {
  const path = fileURLToPath(
    new URL(`../../contract/fixtures/${name}`, import.meta.url),
  );
  return readFileSync(path, "utf8")
    .split("\n")
    .filter((l) => l.trim() !== "");
}

describe("event fixtures", () => {
  const events = fixture("events.jsonl").map(
    (l) => JSON.parse(l) as TypedEvent,
  );

  it("cover every event kind of the contract", () => {
    const kinds = new Set(events.map((e) => e.kind));
    for (const k of EVENT_KINDS) {
      expect(kinds, k).toContain(k);
    }
  });

  it("carry seq exactly on durable kinds", () => {
    for (const e of events) {
      expect(e.seq === undefined, e.kind).toBe(
        EPHEMERAL_EVENT_KINDS.includes(e.kind),
      );
    }
  });
});

describe("decodeCommand", () => {
  const commands = fixture("commands.jsonl");

  it("covers every command kind and passes exactly the sidecar ones", () => {
    const kinds = new Set<string>();
    for (const line of commands) {
      const raw = JSON.parse(line) as Record<string, unknown> & {
        kind: string;
      };
      kinds.add(raw.kind);
      const c = decodeCommand(raw);
      if (SIDECAR_COMMAND_KINDS.includes(raw.kind as never)) {
        expect(c, raw.kind).toEqual(JSON.parse(line));
      } else {
        expect(c, raw.kind).toBeNull();
      }
    }
    for (const k of COMMAND_KINDS) {
      expect(kinds, k).toContain(k);
    }
  });

  it("skips unknown kinds", () => {
    expect(decodeCommand({ v: 1, id: "c", kind: "nope", data: {} })).toBeNull();
  });
});

describe("parseLine", () => {
  it("skips newer versions, refuses commands without an id or not an object", () => {
    expect(
      parseLine('{"v":2,"id":"c","kind":"turn.interrupt","data":{}}'),
    ).toEqual({
      type: "skipped",
      reason: "version",
      id: "c",
      kind: "turn.interrupt",
    });
    expect(parseLine('{"v":1,"kind":"turn.interrupt","data":{}}')).toEqual({
      type: "invalid",
      reason: "id",
    });
    expect(parseLine("null")).toEqual({
      type: "invalid",
      reason: "not_object",
    });
    expect(parseLine("{")).toEqual({ type: "invalid", reason: "not_json" });
  });

  it("takes up to ten attachments with bare file name ids, refuses the rest", () => {
    const send = (attachments: unknown) =>
      parseLine(
        JSON.stringify({
          v: 1,
          id: "c",
          kind: "message.send",
          data: { messageId: "m", text: "hi", origin: "user", attachments },
        }),
      );
    const a = (id: unknown) => ({
      id,
      name: "x.png",
      mediaType: "image/png",
      size: 1,
    });
    expect(send([a("0193a8f2-5d1e-7c3a"), a("img_1.png")]).type).toBe(
      "command",
    );
    expect(send(undefined).type).toBe("command");
    expect(send([]).type).toBe("command");
    const many = Array.from({ length: 10 }, (_, i) => a(`a${i}`));
    expect(send(many).type).toBe("command");
    for (const bad of [
      [...many, a("a10")],
      "a1",
      [null],
      [[]],
      [a(1)],
      [a("")],
      [a(".hidden")],
      [a("../etc")],
      [a("a/b")],
      [a("a\\b")],
      [a("x".repeat(65))],
    ]) {
      expect(send(bad), JSON.stringify(bad)).toEqual({
        type: "invalid",
        reason: "data.attachments",
        id: "c",
      });
    }
  });
});
