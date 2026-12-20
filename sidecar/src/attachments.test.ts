import { mkdtempSync, writeFileSync } from "node:fs";
import { tmpdir } from "node:os";
import { join } from "node:path";

import { describe, expect, it } from "vitest";

import {
  ATTACHMENT_ID,
  attachmentType,
  loadAttachments,
  MAX_ATTACHMENTS,
  MAX_IMAGE_BYTES,
  MAX_PDF_BYTES,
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
    expect(MAX_PDF_BYTES).toBe(limits.maxPdfBytes);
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
const PDF = "%PDF-1.7 spec";
const ascii = (s: string) => [...s].map((c) => c.charCodeAt(0));

function att(
  id: string,
  mediaType = "image/png",
  name = `${id}.png`,
): Attachment {
  return { id, name, mediaType, size: 1 };
}

describe("attachmentType", () => {
  it("tells the type from the magic bytes, refuses anything else", () => {
    expect(attachmentType(Uint8Array.from(PNG))).toBe("image/png");
    expect(attachmentType(Uint8Array.from(ascii("GIF89a...")))).toBe(
      "image/gif",
    );
    expect(attachmentType(Uint8Array.from([0x89, 0x50]))).toBeUndefined();
    expect(
      attachmentType(Uint8Array.from(ascii("<svg></svg>"))),
    ).toBeUndefined();
  });

  it("takes %PDF- at offset 0 for a PDF, not text that merely contains it", () => {
    expect(attachmentType(Uint8Array.from(ascii(PDF)))).toBe("application/pdf");
    expect(
      attachmentType(Uint8Array.from(ascii("spec: %PDF-1.7"))),
    ).toBeUndefined();
  });
});

describe("loadAttachments", () => {
  const dir = mkdtempSync(join(tmpdir(), "flow-att-"));
  writeFileSync(join(dir, "a1"), Uint8Array.from(PNG));
  writeFileSync(join(dir, "txt"), "hello");
  writeFileSync(join(dir, "pdf"), Buffer.from(ascii(PDF)));
  // The files over the limits, one buffer each: an image over 3.7 MB, a PDF
  // of that size (which passes) and a PDF over 15 MB.
  const bigImage = Buffer.alloc(MAX_IMAGE_BYTES + 1);
  bigImage.set(PNG);
  writeFileSync(join(dir, "big-img"), bigImage);
  const midPdf = Buffer.alloc(MAX_IMAGE_BYTES + 1);
  midPdf.set(ascii(PDF));
  writeFileSync(join(dir, "mid-pdf"), midPdf);
  const bigPdf = Buffer.alloc(MAX_PDF_BYTES + 1);
  bigPdf.set(ascii(PDF));
  writeFileSync(join(dir, "big-pdf"), bigPdf);

  it("reads a file as a base64 image block, the type from the bytes", async () => {
    // The declared type is wrong on purpose: it is never trusted.
    const blocks = await loadAttachments(dir, [att("a1", "image/gif")]);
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

  it("reads a PDF as a base64 document block titled with its name", async () => {
    // The declared type is wrong on purpose: it is never trusted.
    const blocks = await loadAttachments(dir, [
      att("pdf", "text/plain", "spec.pdf"),
    ]);
    expect(blocks).toEqual([
      {
        type: "document",
        source: {
          type: "base64",
          media_type: "application/pdf",
          data: Buffer.from(ascii(PDF)).toString("base64"),
        },
        title: "spec.pdf",
      },
    ]);
    // No name, no title.
    const unnamed = await loadAttachments(dir, [att("pdf", "text/plain", "")]);
    expect(unnamed[0]).not.toHaveProperty("title");
  });

  it("keeps the attachments' order across kinds", async () => {
    const blocks = await loadAttachments(dir, [
      att("pdf", "application/pdf", "spec.pdf"),
      att("a1"),
    ]);
    expect(blocks.map((b) => b.type)).toEqual(["document", "image"]);
  });

  it("limits an image to 3.7 MB, the same size fine for a PDF, a PDF to 15 MB", async () => {
    await expect(loadAttachments(dir, [att("big-img")])).rejects.toThrow(
      /big-img: too large/,
    );
    expect((await loadAttachments(dir, [att("mid-pdf")]))[0].type).toBe(
      "document",
    );
    await expect(loadAttachments(dir, [att("big-pdf")])).rejects.toThrow(
      /big-pdf: too large/,
    );
  });

  it("fails naming the attachment: missing, unknown type, bad id", async () => {
    await expect(
      loadAttachments(dir, [att("a1"), att("gone")]),
    ).rejects.toThrow(/gone/);
    await expect(
      loadAttachments(dir, [att("txt", "application/pdf", "x.pdf")]),
    ).rejects.toThrow(/txt: not an image or a PDF/);
    await expect(loadAttachments(dir, [att("../a1")])).rejects.toThrow(
      /bad id/,
    );
  });
});
