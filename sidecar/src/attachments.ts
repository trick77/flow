// Attachments of a message: image files the host stored, one per attachment
// named by its id, turned into the image blocks of the SDK user message.

import { readFile, stat } from "node:fs/promises";
import { join } from "node:path";

import type { SDKUserMessage } from "@anthropic-ai/claude-agent-sdk";

import type { Attachment } from "./contract/events.gen.js";
import { NAME_RE } from "./requests.js";

type ContentBlock = Exclude<
  SDKUserMessage["message"]["content"],
  string
>[number];

// ImageBlock is the SDK's image block with an inline (base64) source.
export type ImageBlock = Extract<ContentBlock, { type: "image" }> & {
  source: { type: "base64" };
};

export type ImageType = ImageBlock["source"]["media_type"];

// MAX_IMAGE_BYTES: the largest attachment file read, 3.7 MB: under the
// model API's 5 MB per image once base64-encoded.
export const MAX_IMAGE_BYTES = 3_700_000;

// MAX_ATTACHMENTS: the most attachments one message carries.
export const MAX_ATTACHMENTS = 10;

// ATTACHMENT_ID: an id that names a file in the attachment directory and
// nothing else (no separator, no leading dot), the rule the host checks it by.
export const ATTACHMENT_ID = NAME_RE;

function startsWith(b: Uint8Array, at: number, sig: readonly number[]) {
  if (b.length < at + sig.length) return false;
  return sig.every((v, i) => b[at + i] === v);
}

function ascii(s: string): number[] {
  return [...s].map((c) => c.charCodeAt(0));
}

// imageType tells the type from the magic bytes; the type an attachment
// declares is display only.
export function imageType(bytes: Uint8Array): ImageType | undefined {
  if (startsWith(bytes, 0, [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a]))
    return "image/png";
  if (startsWith(bytes, 0, [0xff, 0xd8, 0xff])) return "image/jpeg";
  if (
    startsWith(bytes, 0, ascii("GIF87a")) ||
    startsWith(bytes, 0, ascii("GIF89a"))
  )
    return "image/gif";
  if (
    startsWith(bytes, 0, ascii("RIFF")) &&
    startsWith(bytes, 8, ascii("WEBP"))
  )
    return "image/webp";
  return undefined;
}

function failure(id: string, why: string): Error {
  return new Error(`attachment ${id}: ${why}`);
}

async function loadImage(dir: string, id: string): Promise<ImageBlock> {
  if (!ATTACHMENT_ID.test(id)) throw failure(id, "bad id");
  const path = join(dir, id);
  let bytes: Buffer;
  try {
    const st = await stat(path);
    if (!st.isFile()) throw failure(id, "not a file");
    if (st.size > MAX_IMAGE_BYTES) throw failure(id, "too large");
    bytes = await readFile(path);
  } catch (err) {
    if (err instanceof Error && err.message.startsWith(`attachment ${id}:`))
      throw err;
    const code = (err as NodeJS.ErrnoException | null)?.code;
    throw failure(id, `unreadable (${code ?? "error"})`);
  }
  // The file may have grown between stat and read.
  if (bytes.length > MAX_IMAGE_BYTES) throw failure(id, "too large");
  const mediaType = imageType(bytes);
  if (mediaType === undefined) throw failure(id, "not an image");
  return {
    type: "image",
    source: {
      type: "base64",
      media_type: mediaType,
      data: bytes.toString("base64"),
    },
  };
}

// loadImages reads the attachments' files from dir, in order. Any one that
// cannot be used fails the whole set; the error names its id.
export async function loadImages(
  dir: string | undefined,
  atts: Attachment[],
): Promise<ImageBlock[]> {
  if (atts.length === 0) return [];
  if (typeof dir !== "string" || dir === "")
    throw failure(atts[0].id, "no attachment directory");
  return Promise.all(atts.map((a) => loadImage(dir, a.id)));
}
