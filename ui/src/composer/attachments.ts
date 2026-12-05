import { useCallback, useEffect, useRef, useState } from "react";

import { uploadAttachment } from "../api";
import type { Attachment, ErrorCode } from "../api/types.gen";

// Images attached to the next message: prepared in the browser (scaled to
// what the model reads, re-encoded when the type or size will not do),
// previewed from object URLs, uploaded only when the message is sent.

export const MAX_ATTACHMENTS = 10;
// 3.7 MB: under 5 MB once base64-encoded (about 4.93 MB), the strictest
// per-image limit among the model APIs; the server and the sidecar use the
// same number.
export const MAX_BYTES = 3_700_000;
// All images of one message together (prepared bytes): keeps the base64
// request under the model APIs' request limit.
export const MAX_TOTAL_BYTES = 20 << 20;
// The longest edge the models read; a larger image only costs bytes.
export const MAX_EDGE = 2576;
export const ACCEPTED_TYPES = [
  "image/png",
  "image/jpeg",
  "image/gif",
  "image/webp",
] as const;

// AttachErrorKey: a key of the composer namespace.
export type AttachErrorKey =
  "attachTooMany" | "attachNotImage" | "attachTooLarge" | "attachTotalTooLarge";

export class AttachError extends Error {
  readonly key: AttachErrorKey;

  constructor(key: AttachErrorKey) {
    super(key);
    this.name = "AttachError";
    this.key = key;
  }
}

type Accepted = (typeof ACCEPTED_TYPES)[number];

function readHead(blob: Blob, n: number): Promise<ArrayBuffer> {
  const head = blob.slice(0, n);
  if (typeof head.arrayBuffer === "function") return head.arrayBuffer();
  return new Promise((resolve, reject) => {
    const r = new FileReader();
    r.onload = () => resolve(r.result as ArrayBuffer);
    r.onerror = () => reject(r.error);
    r.readAsArrayBuffer(head);
  });
}

// sniff names the accepted type the bytes are, whatever the file claims:
// the server and the models go by the bytes.
export async function sniff(blob: Blob): Promise<Accepted | null> {
  const b = new Uint8Array(await readHead(blob, 12));
  const at = (off: number, sig: number[]) =>
    b.length >= off + sig.length && sig.every((v, i) => b[off + i] === v);
  const ascii = (s: string) => Array.from(s, (c) => c.charCodeAt(0));
  if (at(0, [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a])) {
    return "image/png";
  }
  if (at(0, [0xff, 0xd8, 0xff])) return "image/jpeg";
  if (at(0, ascii("GIF87a")) || at(0, ascii("GIF89a"))) return "image/gif";
  if (at(0, ascii("RIFF")) && at(8, ascii("WEBP"))) return "image/webp";
  return null;
}

function encode(
  bitmap: ImageBitmap,
  width: number,
  height: number,
  type: "image/png" | "image/jpeg",
  quality = 0.9,
): Promise<Blob | null> {
  const canvas = document.createElement("canvas");
  canvas.width = width;
  canvas.height = height;
  const ctx = canvas.getContext("2d");
  if (!ctx) return Promise.resolve(null);
  if (type === "image/jpeg") {
    // JPEG has no alpha: transparent parts turn white, not black.
    ctx.fillStyle = "#fff";
    ctx.fillRect(0, 0, width, height);
  }
  ctx.drawImage(bitmap, 0, 0, width, height);
  return new Promise((resolve) => canvas.toBlob(resolve, type, quality));
}

// prepareImage gives the bytes to upload: an accepted type by its bytes
// within the edge and size limits unchanged (typed as its bytes are),
// anything else the browser decodes, scales and re-encodes. PNG stays PNG
// unless too large; the rest, and anything too large, becomes JPEG at 0.9,
// then 0.8, then 0.8 at three quarters of the size.
export async function prepareImage(file: File): Promise<Blob> {
  let bitmap: ImageBitmap;
  try {
    bitmap = await createImageBitmap(file);
  } catch {
    throw new AttachError("attachNotImage");
  }
  try {
    const kind = await sniff(file).catch(() => null);
    const edge = Math.max(bitmap.width, bitmap.height);
    if (kind && edge <= MAX_EDGE && file.size <= MAX_BYTES) {
      return file.type === kind ? file : new Blob([file], { type: kind });
    }
    const scale = Math.min(1, MAX_EDGE / edge);
    const width = Math.max(1, Math.round(bitmap.width * scale));
    const height = Math.max(1, Math.round(bitmap.height * scale));
    const jpeg = (w: number, h: number, q: number) =>
      encode(bitmap, w, h, "image/jpeg", q);
    let out =
      kind === "image/png" && file.size <= MAX_BYTES
        ? await encode(bitmap, width, height, "image/png")
        : await jpeg(width, height, 0.9);
    if (out && out.size > MAX_BYTES && out.type === "image/png") {
      out = await jpeg(width, height, 0.9);
    }
    if (out && out.size > MAX_BYTES) out = await jpeg(width, height, 0.8);
    if (out && out.size > MAX_BYTES) {
      out = await jpeg(
        Math.max(1, Math.round(width * 0.75)),
        Math.max(1, Math.round(height * 0.75)),
        0.8,
      );
    }
    if (!out) throw new AttachError("attachNotImage");
    if (out.size > MAX_BYTES) throw new AttachError("attachTooLarge");
    return out;
  } finally {
    bitmap.close();
  }
}

const EXT: Record<string, string> = {
  "image/png": "png",
  "image/jpeg": "jpg",
  "image/gif": "gif",
  "image/webp": "webp",
};

// The server's limit on a name: bytes of UTF-8.
export const MAX_NAME_BYTES = 255;

const utf8 = new TextEncoder();
// eslint-disable-next-line no-control-regex
const CONTROL = /[\u0000-\u001f\u007f-\u009f]/g;

// fileName: the name shown and stored, as the server takes it: no control
// characters, at most MAX_NAME_BYTES with its extension kept. A pasted
// image has none, a converted one gets the extension of its new type.
export function fileName(file: File, blob: Blob): string {
  const ext = EXT[blob.type] ?? "jpg";
  const name = file.name.replace(CONTROL, "");
  const dot = name.lastIndexOf(".");
  let base = dot > 0 ? name.slice(0, dot) : name;
  const tail = blob === file && dot > 0 ? name.slice(dot) : `.${ext}`;
  if (base.trim() === "") return `image.${ext}`;
  const room = MAX_NAME_BYTES - utf8.encode(tail).length;
  if (utf8.encode(base).length > room) {
    let out = "";
    let used = 0;
    // By code point: a surrogate pair is never split.
    for (const ch of base) {
      const n = utf8.encode(ch).length;
      if (used + n > room) break;
      out += ch;
      used += n;
    }
    base = out;
  }
  return `${base}${tail}`;
}

export interface AttachmentItem {
  id: string;
  name: string;
  blob: Blob;
  // An object URL for the preview, revoked when the item goes.
  url: string;
}

// AttachmentSource: a prepared image without its preview, as one composer
// hands it to another.
export type AttachmentSource = Pick<AttachmentItem, "id" | "name" | "blob">;

// Draft: the first message of a session started with images: the server
// makes the session without sending it, the app uploads the images and
// sends it under clientId.
export interface Draft {
  clientId: string;
  text: string;
  items: AttachmentSource[];
}

// FailedDraft: a first message whose upload or send failed, for the
// session's composer to show for a send by hand.
export interface FailedDraft extends Draft {
  error: ErrorCode;
}

// uploadAll stores the images one after another, in order; the first
// failure ends it.
export async function uploadAll(
  sessionId: string,
  items: readonly AttachmentSource[],
): Promise<Attachment[]> {
  const stored: Attachment[] = [];
  for (const it of items) {
    stored.push(await uploadAttachment(sessionId, it.id, it.blob, it.name));
  }
  return stored;
}

// useAttachments keeps the images of the next message. Each message has
// ids of its own: removing a queued message deletes its files by id.
export function useAttachments() {
  const [items, setItems] = useState<AttachmentItem[]>([]);
  const [busy, setBusy] = useState(false);
  const [error, setError] = useState<AttachErrorKey | null>(null);
  // The items as of the last change, for counting while adds run and for
  // revoking on unmount.
  const itemsRef = useRef<AttachmentItem[]>([]);
  const mounted = useRef(true);
  // Adds run one after another: the count stays exact.
  const chain = useRef<Promise<void>>(Promise.resolve());
  const pending = useRef(0);

  const commit = useCallback((next: AttachmentItem[]) => {
    itemsRef.current = next;
    setItems(next);
  }, []);

  useEffect(() => {
    mounted.current = true;
    // Items kept across an unmount and mount (StrictMode) lost their URLs
    // to the unmount: they get fresh ones.
    const keep = itemsRef.current;
    if (keep.length > 0) {
      commit(
        keep.map(({ id, name, blob }) => ({
          id,
          name,
          blob,
          url: URL.createObjectURL(blob),
        })),
      );
    }
    return () => {
      mounted.current = false;
      itemsRef.current.forEach((it) => URL.revokeObjectURL(it.url));
    };
  }, [commit]);

  const add = useCallback(
    (files: Iterable<File>) => {
      const list = Array.from(files);
      if (list.length === 0) return Promise.resolve();
      setError(null);
      setBusy(true);
      pending.current++;
      const run = async () => {
        let first: AttachErrorKey | null = null;
        for (const file of list) {
          if (!mounted.current) return;
          if (itemsRef.current.length >= MAX_ATTACHMENTS) {
            first ??= "attachTooMany";
            break;
          }
          try {
            const blob = await prepareImage(file);
            if (!mounted.current) return;
            const total = itemsRef.current.reduce(
              (sum, it) => sum + it.blob.size,
              0,
            );
            if (total + blob.size > MAX_TOTAL_BYTES) {
              // A smaller one after it may still fit.
              first ??= "attachTotalTooLarge";
              continue;
            }
            const item: AttachmentItem = {
              id: crypto.randomUUID(),
              name: fileName(file, blob),
              blob,
              url: URL.createObjectURL(blob),
            };
            commit([...itemsRef.current, item]);
          } catch (err) {
            first ??= err instanceof AttachError ? err.key : "attachNotImage";
          }
        }
        if (first && mounted.current) setError(first);
      };
      const done = chain.current.then(run).finally(() => {
        pending.current--;
        if (pending.current === 0 && mounted.current) setBusy(false);
      });
      chain.current = done;
      return done;
    },
    [commit],
  );

  const remove = useCallback(
    (id: string) => {
      const gone = itemsRef.current.find((it) => it.id === id);
      if (!gone) return;
      URL.revokeObjectURL(gone.url);
      commit(itemsRef.current.filter((it) => it.id !== id));
      setError(null);
    },
    [commit],
  );

  const clear = useCallback(() => {
    itemsRef.current.forEach((it) => URL.revokeObjectURL(it.url));
    commit([]);
  }, [commit]);

  // reset shows these images instead of the current ones, under URLs of its
  // own.
  const reset = useCallback(
    (next: readonly AttachmentSource[]) => {
      itemsRef.current.forEach((it) => URL.revokeObjectURL(it.url));
      commit(
        next.map(({ id, name, blob }) => ({
          id,
          name,
          blob,
          url: URL.createObjectURL(blob),
        })),
      );
      setError(null);
    },
    [commit],
  );

  // renewIds gives every image a fresh id, for a new message: same bytes,
  // same preview.
  const renewIds = useCallback(() => {
    if (itemsRef.current.length === 0) return;
    commit(itemsRef.current.map((it) => ({ ...it, id: crypto.randomUUID() })));
  }, [commit]);

  const dismissError = useCallback(() => setError(null), []);

  return {
    items,
    busy,
    error,
    add,
    remove,
    clear,
    reset,
    renewIds,
    dismissError,
  };
}
