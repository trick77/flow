// Attachments of a message: files the host stored, one per attachment named
// by its id, turned into the content blocks of the SDK user message: an image
// into an image block, a PDF into a document block. The kind is told from the
// file's bytes; the type an attachment declares is display only.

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

// DocumentBlock is the SDK's document block with an inline (base64) source.
export type DocumentBlock = Extract<ContentBlock, { type: "document" }> & {
  source: { type: "base64" };
};

// AttachmentBlock is one attachment as a block of the user message.
export type AttachmentBlock = ImageBlock | DocumentBlock;

export type ImageType = ImageBlock["source"]["media_type"];

// AttachmentType is what an attachment's bytes may say: one of the image
// types, or a PDF.
export type AttachmentType = ImageType | "application/pdf";

// MAX_IMAGE_BYTES: the largest image attachment file read, 3.7 MB: under the
// model API's 5 MB per image once base64-encoded.
export const MAX_IMAGE_BYTES = 3_700_000;

// MAX_PDF_BYTES: the largest PDF attachment file read, 15 MB: the same number
// as the server's MaxAttachmentPDF, fixture maxPdfBytes.
export const MAX_PDF_BYTES = 15_000_000;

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

// attachmentType tells the type from the magic bytes; the type an attachment
// declares is display only. A PDF is the bytes' %PDF- at offset 0, the prefix
// the server's http.DetectContentType matches.
export function attachmentType(bytes: Uint8Array): AttachmentType | undefined {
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
  if (startsWith(bytes, 0, ascii("%PDF-"))) return "application/pdf";
  return undefined;
}

function failure(id: string, why: string): Error {
  return new Error(`attachment ${id}: ${why}`);
}

// loadAttachment reads one attachment's file: an image as an image block, a
// PDF as a document block titled with the attachment's name.
async function loadAttachment(
  dir: string,
  id: string,
  name: string,
): Promise<AttachmentBlock> {
  if (!ATTACHMENT_ID.test(id)) throw failure(id, "bad id");
  const path = join(dir, id);
  let bytes: Buffer;
  try {
    const st = await stat(path);
    if (!st.isFile()) throw failure(id, "not a file");
    // Before the type is known, only the larger limit may refuse.
    if (st.size > MAX_PDF_BYTES) throw failure(id, "too large");
    bytes = await readFile(path);
  } catch (err) {
    if (err instanceof Error && err.message.startsWith(`attachment ${id}:`))
      throw err;
    const code = (err as NodeJS.ErrnoException | null)?.code;
    throw failure(id, `unreadable (${code ?? "error"})`);
  }
  const kind = attachmentType(bytes);
  if (kind === undefined) throw failure(id, "not an image or a PDF");
  // The file may have grown between stat and read; the limit is the detected
  // type's.
  const limit = kind === "application/pdf" ? MAX_PDF_BYTES : MAX_IMAGE_BYTES;
  if (bytes.length > limit) throw failure(id, "too large");
  const data = bytes.toString("base64");
  if (kind !== "application/pdf")
    return {
      type: "image",
      source: { type: "base64", media_type: kind, data },
    };
  const doc: DocumentBlock = {
    type: "document",
    source: { type: "base64", media_type: "application/pdf", data },
  };
  if (name !== "") doc.title = name;
  return doc;
}

// loadAttachments reads the attachments' files from dir, in order, into the
// blocks of the user message. Any one that cannot be used fails the whole
// set; the error names its id.
export async function loadAttachments(
  dir: string | undefined,
  atts: Attachment[],
): Promise<AttachmentBlock[]> {
  if (atts.length === 0) return [];
  if (typeof dir !== "string" || dir === "")
    throw failure(atts[0].id, "no attachment directory");
  return Promise.all(atts.map((a) => loadAttachment(dir, a.id, a.name)));
}
