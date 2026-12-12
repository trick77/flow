import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import {
  ATTACHMENT_ID,
  imageType,
  loadImages,
  MAX_ATTACHMENTS,
  MAX_IMAGE_BYTES,
} from "./attachments.js";
import type { Attachment } from "./contract/events.gen.js";
import { fixtureLines } from "./testing/schema.js";

// One fixture each for the sidecar, the host (backend/internal/flowdproto and
// backend/internal/layout) and the browser (ui/src/composer/attachments.ts).
describe("shared attachment fixtures", () => {
  it("keep the limits", () => {
    const limits = Object.fromEntries(
      fixtureLines<{ in: string; out: number }>("attachments.jsonl").map(
        (c) => [c.in, c.out],
      ),
    );
    expect(MAX_IMAGE_BYTES).toBe(limits.maxBytes);
    expect(MAX_ATTACHMENTS).toBe(limits.maxCount);
  });

  it("keep the ids", () => {
    const ids = fixtureLines<{ case: string; in: string; out: boolean }>(
      "names.jsonl",
    );
    expect(ids.length).toBeGreaterThan(0);
    for (const c of ids) {
      expect(ATTACHMENT_ID.test(c.in), c.case).toBe(c.out);
    }
  });
});

const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3];
const ascii = (s: string) => [...s].map((c) => c.charCodeAt(0));

function att(id: string, mediaType = "image/png"): Attachment {
  return { id, name: `${id}.png`, mediaType, size: 1 };
}

describe("imageType", () => {
  it("tells the type from the magic bytes, refuses anything else", () => {
    expect(imageType(Uint8Array.from(PNG))).toBe("image/png");
    expect(imageType(Uint8Array.from(ascii("GIF89a...")))).toBe("image/gif");
    expect(imageType(Uint8Array.from([0x89, 0x50]))).toBeUndefined();
    expect(imageType(Uint8Array.from(ascii("<svg></svg>")))).toBeUndefined();
  });
});

describe("loadImages", () => {
  const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
  writeFileSync(join(dir, "a1"), Uint8Array.from(PNG));
  writeFileSync(join(dir, "txt"), "hello");
  writeFileSync(join(dir, "big"), Buffer.alloc(MAX_IMAGE_BYTES + 1, 0xff));

  it("reads a file as a base64 image block, the type from the bytes", async () => {
    // The declared type is wrong on purpose: it is never trusted.
    const blocks = await loadImages(dir, [att("a1", "image/gif")]);
    expect(blocks).toEqual([
      {
        type: "image",
        source: {
          type: "base64",
          media_type: "image/png",
          data: Buffer.from(PNG).toString("base64"),
        },
      },
    ]);
  });

  it("fails naming the attachment: missing, too large, unknown type, bad id", async () => {
    await expect(loadImages(dir, [att("a1"), att("gone")])).rejects.toThrow(
      /gone/,
    );
    await expect(loadImages(dir, [att("big")])).rejects.toThrow(
      /big: too large/,
    );
    await expect(loadImages(dir, [att("txt")])).rejects.toThrow(
      /txt: not an image/,
    );
    await expect(loadImages(dir, [att("../a1")])).rejects.toThrow(/bad id/);
  });
});
