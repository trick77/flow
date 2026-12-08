import { mkdirSync, mkdtempSync, writeFileSync } from "node:fs";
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

type Case = { case: string } & (
  | { fn: "limit"; in: string; out: number }
  | { fn: "id"; in: string; out: boolean }
);

// One fixture for the sidecar, the host (backend/internal/flowdproto and
// backend/internal/layout) and the browser (ui/src/composer/attachments.ts).
describe("shared attachment fixture", () => {
  const cases = fixtureLines<Case>("attachments.jsonl");

  it("keeps the limits", () => {
    const limits = Object.fromEntries(
      cases.filter((c) => c.fn === "limit").map((c) => [c.in, c.out]),
    );
    expect(MAX_IMAGE_BYTES).toBe(limits.maxBytes);
    expect(MAX_ATTACHMENTS).toBe(limits.maxCount);
  });

  it("keeps the ids", () => {
    const ids = cases.filter((c) => c.fn === "id");
    expect(ids.length).toBeGreaterThan(0);
    for (const c of ids) {
      expect(ATTACHMENT_ID.test(c.in), c.case).toBe(c.out);
    }
  });
});

const PNG = [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 1, 2, 3];
const JPEG = [0xff, 0xd8, 0xff, 0xe0, 0, 0x10];
const ascii = (s: string) => [...s].map((c) => c.charCodeAt(0));

function att(id: string, mediaType = "image/png"): Attachment {
  return { id, name: `${id}.png`, mediaType, size: 1 };
}

describe("imageType", () => {
  it("tells the type from the magic bytes", () => {
    expect(imageType(Uint8Array.from(PNG))).toBe("image/png");
    expect(imageType(Uint8Array.from(JPEG))).toBe("image/jpeg");
    expect(imageType(Uint8Array.from(ascii("GIF87a...")))).toBe("image/gif");
    expect(imageType(Uint8Array.from(ascii("GIF89a...")))).toBe("image/gif");
    expect(imageType(Uint8Array.from(ascii("RIFF\0\0\0\0WEBPVP8 ")))).toBe(
      "image/webp",
    );
  });

  it("refuses anything else, short input included", () => {
    expect(imageType(new Uint8Array())).toBeUndefined();
    expect(imageType(Uint8Array.from([0x89, 0x50]))).toBeUndefined();
    expect(
      imageType(Uint8Array.from(ascii("RIFF\0\0\0\0WAVE"))),
    ).toBeUndefined();
    expect(imageType(Uint8Array.from(ascii("<svg></svg>")))).toBeUndefined();
  });
});

describe("loadImages", () => {
  const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
  writeFileSync(join(dir, "a1"), Uint8Array.from(PNG));
  writeFileSync(join(dir, "b2"), Uint8Array.from(JPEG));
  writeFileSync(join(dir, "txt"), "hello");
  writeFileSync(join(dir, "big"), Buffer.alloc(MAX_IMAGE_BYTES + 1, 0xff));
  mkdirSync(join(dir, "sub"));

  it("reads each file in order as a base64 image block, the type from the bytes", async () => {
    // The declared type is wrong on purpose: it is never trusted.
    const blocks = await loadImages(dir, [att("a1", "image/gif"), att("b2")]);
    expect(blocks).toEqual([
      {
        type: "image",
        source: {
          type: "base64",
          media_type: "image/png",
          data: Buffer.from(PNG).toString("base64"),
        },
      },
      {
        type: "image",
        source: {
          type: "base64",
          media_type: "image/jpeg",
          data: Buffer.from(JPEG).toString("base64"),
        },
      },
    ]);
  });

  it("fails naming the attachment: no dir, missing, not a file, too large, unknown type, bad id", async () => {
    await expect(loadImages(undefined, [att("a1")])).rejects.toThrow(/a1/);
    await expect(loadImages(dir, [att("a1"), att("gone")])).rejects.toThrow(
      /gone/,
    );
    await expect(loadImages(dir, [att("sub")])).rejects.toThrow(/sub/);
    await expect(loadImages(dir, [att("big")])).rejects.toThrow(
      /big: too large/,
    );
    await expect(loadImages(dir, [att("txt")])).rejects.toThrow(
      /txt: not an image/,
    );
    await expect(loadImages(dir, [att("../a1")])).rejects.toThrow(/bad id/);
  });

  it("needs no dir for no attachments", async () => {
    expect(await loadImages(undefined, [])).toEqual([]);
  });
});
