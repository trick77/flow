/// <reference types="node" />
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { act, renderHook, waitFor } from "@testing-library/react";

import {
  fileName,
  MAX_ATTACHMENTS,
  MAX_BYTES,
  MAX_EDGE,
  MAX_NAME_BYTES,
  MAX_TOTAL_BYTES,
  prepareImage,
  useAttachments,
} from "./attachments";

const ascii = (s: string) => Array.from(s, (c) => c.charCodeAt(0));
// The leading bytes of each accepted type.
const MAGIC: Record<string, number[]> = {
  "image/png": [0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a],
  "image/jpeg": [0xff, 0xd8, 0xff, 0xe0],
  "image/gif": ascii("GIF89a"),
  "image/webp": [...ascii("RIFF"), 0, 0, 0, 0, ...ascii("WEBP")],
};

// file: a file of the given type whose bytes start as that type's do;
// magic overrides them (an empty one: no image signature at all).
function file(
  name: string,
  type: string,
  size = 16,
  magic: number[] = MAGIC[type] ?? [],
): File {
  const bytes = new Uint8Array(Math.max(size, magic.length));
  bytes.set(magic);
  return new File([bytes], name, { type });
}

// stubImages makes createImageBitmap answer the given size (or fail for a
// file named "bad*") and the canvas encode to blobs of the given sizes.
function stubImages(
  dims: { width: number; height: number },
  encoded: Partial<Record<string, number>> = {},
) {
  const close = vi.fn();
  vi.stubGlobal(
    "createImageBitmap",
    vi.fn(async (f: File) => {
      if (f.name.startsWith("bad"))
        throw new DOMException("no", "InvalidStateError");
      return { ...dims, close };
    }),
  );
  const draws: { width: number; height: number }[] = [];
  vi.spyOn(HTMLCanvasElement.prototype, "getContext").mockImplementation(
    function (this: HTMLCanvasElement) {
      return {
        fillStyle: "",
        fillRect: vi.fn(),
        drawImage: vi.fn(() =>
          draws.push({ width: this.width, height: this.height }),
        ),
      } as unknown as CanvasRenderingContext2D;
    } as unknown as HTMLCanvasElement["getContext"],
  );
  vi.spyOn(HTMLCanvasElement.prototype, "toBlob").mockImplementation(
    (cb: BlobCallback, type?: string) => {
      const t = type ?? "image/png";
      cb(new Blob([new Uint8Array(encoded[t] ?? 100)], { type: t }));
    },
  );
  return { close, draws };
}

function stubUrls() {
  let n = 0;
  const create = vi.fn(() => `blob:${++n}`);
  const revoke = vi.fn();
  URL.createObjectURL = create;
  URL.revokeObjectURL = revoke;
  return { create, revoke };
}

afterEach(() => {
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

// One fixture for the browser, the server and the sidecar. vitest runs in ui/.
describe("shared attachment fixture", () => {
  const cases = readFileSync(
    join(process.cwd(), "..", "contract", "fixtures", "attachments.jsonl"),
    "utf8",
  )
    .split("\n")
    .filter((l) => l.trim() !== "")
    .map(
      (l) =>
        JSON.parse(l) as {
          case: string;
          fn: "limit" | "id";
          in: string;
          out: unknown;
        },
    );

  it("keeps the limits", () => {
    const limits = Object.fromEntries(
      cases.filter((c) => c.fn === "limit").map((c) => [c.in, c.out]),
    );
    expect({
      maxBytes: MAX_BYTES,
      maxCount: MAX_ATTACHMENTS,
      maxTotalBytes: MAX_TOTAL_BYTES,
    }).toEqual(limits);
  });

  it("makes ids of the form the fixture calls valid", async () => {
    stubImages({ width: 10, height: 10 });
    stubUrls();
    const { result } = renderHook(() => useAttachments());
    await act(() => result.current.add([file("a.png", "image/png")]));
    const form = (id: string) => id.replace(/[0-9a-f]/g, "x");
    const valid = cases.filter((c) => c.fn === "id" && c.out === true);
    expect(valid.map((c) => form(c.in))).toContain(
      form(result.current.items[0].id),
    );
  });
});

describe("prepareImage", () => {
  it("passes a small accepted image through unchanged", async () => {
    const { close } = stubImages({ width: 800, height: 600 });
    const f = file("a.png", "image/png");
    expect(await prepareImage(f)).toBe(f);
    expect(close).toHaveBeenCalled();
  });

  it("scales a large PNG to the edge limit and keeps it PNG", async () => {
    const { draws } = stubImages({ width: MAX_EDGE * 2, height: MAX_EDGE });
    const out = await prepareImage(file("big.png", "image/png"));
    expect(out.type).toBe("image/png");
    expect(draws).toEqual([{ width: MAX_EDGE, height: MAX_EDGE / 2 }]);
  });

  it("re-encodes a PNG as JPEG when the PNG stays too large", async () => {
    stubImages(
      { width: 1000, height: 1000 },
      { "image/png": MAX_BYTES + 1, "image/jpeg": 500 },
    );
    const out = await prepareImage(
      file("huge.png", "image/png", MAX_BYTES + 1),
    );
    expect(out.type).toBe("image/jpeg");
  });

  it("converts another decodable type to JPEG without upscaling", async () => {
    const { draws } = stubImages({ width: 300, height: 200 });
    const out = await prepareImage(file("a.bmp", "image/bmp"));
    expect(out.type).toBe("image/jpeg");
    expect(draws).toEqual([{ width: 300, height: 200 }]);
  });

  it("rejects a file that does not decode", async () => {
    stubImages({ width: 10, height: 10 });
    await expect(prepareImage(file("bad.txt", "text/plain"))).rejects.toThrow(
      "attachNotImage",
    );
  });

  it("rejects an image still too large after re-encoding", async () => {
    stubImages({ width: 1000, height: 1000 }, { "image/jpeg": MAX_BYTES + 1 });
    await expect(
      prepareImage(file("huge.jpg", "image/jpeg", MAX_BYTES + 1)),
    ).rejects.toThrow("attachTooLarge");
  });

  it("goes by the bytes: a BMP named shot.png is re-encoded", async () => {
    const { draws } = stubImages({ width: 300, height: 200 });
    const f = file("shot.png", "image/png", 64, ascii("BM"));
    const out = await prepareImage(f);
    expect(out).not.toBe(f);
    expect(out.type).toBe("image/jpeg");
    expect(draws).toEqual([{ width: 300, height: 200 }]);
    expect(fileName(f, out)).toBe("shot.jpg");
  });

  it("passes each accepted type through, typed as its bytes are", async () => {
    stubImages({ width: 100, height: 100 });
    for (const type of Object.keys(MAGIC)) {
      const f = file("x", type);
      expect(await prepareImage(f)).toBe(f);
    }
    // A PNG that says it is a JPEG goes up as the PNG it is.
    const liar = file("a.jpg", "image/jpeg", 16, MAGIC["image/png"]);
    const out = await prepareImage(liar);
    expect(out.type).toBe("image/png");
    expect(out.size).toBe(liar.size);
  });

  it("makes a 6 MB PNG within the edge limit a JPEG under the cap", async () => {
    expect(MAX_BYTES).toBe(3_700_000);
    const { draws } = stubImages(
      { width: 2000, height: 1500 },
      { "image/png": 6_000_000, "image/jpeg": 900_000 },
    );
    const out = await prepareImage(file("photo.png", "image/png", 6_000_000));
    expect(out.type).toBe("image/jpeg");
    expect(out.size).toBeLessThanOrEqual(MAX_BYTES);
    // Straight to JPEG: no PNG attempt at that size.
    expect(draws).toEqual([{ width: 2000, height: 1500 }]);
  });

  it("lowers the quality, then the size, before giving up", async () => {
    stubImages({ width: 2000, height: 1000 });
    const tries: { q: number; w: number }[] = [];
    vi.spyOn(HTMLCanvasElement.prototype, "toBlob").mockImplementation(
      function (this: HTMLCanvasElement, cb: BlobCallback, t, q) {
        tries.push({ q: q as number, w: this.width });
        const fits = this.width < 2000;
        cb(
          new Blob([new Uint8Array(fits ? 100 : MAX_BYTES + 1)], {
            type: t ?? "image/png",
          }),
        );
      },
    );
    const out = await prepareImage(
      file("big.jpg", "image/jpeg", MAX_BYTES + 1),
    );
    expect(out.size).toBe(100);
    expect(tries).toEqual([
      { q: 0.9, w: 2000 },
      { q: 0.8, w: 2000 },
      { q: 0.8, w: 1500 },
    ]);
  });
});

describe("fileName", () => {
  const png = new Blob([], { type: "image/png" });

  it("cuts a long name to the server's limit, keeping its extension", () => {
    const f = file(`${"图".repeat(100)}.png`, "image/png");
    expect(new TextEncoder().encode(f.name).length).toBe(304);
    const name = fileName(f, f);
    expect(new TextEncoder().encode(name).length).toBeLessThanOrEqual(
      MAX_NAME_BYTES,
    );
    expect(name).toBe(`${"图".repeat(83)}.png`);
  });

  it("never splits a character made of two code units", () => {
    const f = file(`a${"😀".repeat(80)}.png`, "image/png");
    const name = fileName(f, f);
    expect(name).toBe(`a${"😀".repeat(62)}.png`);
    expect(name).not.toMatch(/[\ud800-\udfff](?![\udc00-\udfff])/u);
  });

  it("drops control characters and names an empty one image.<ext>", () => {
    const f = file("a\u0000b\nc\u007f.png", "image/png");
    expect(fileName(f, f)).toBe("abc.png");
    expect(fileName(file("\u0001\u0002", "image/png"), png)).toBe("image.png");
    expect(fileName(file("", "image/png"), png)).toBe("image.png");
  });
});

describe("useAttachments", () => {
  it("adds in order, names pasted images and refuses beyond the limit", async () => {
    stubImages({ width: 10, height: 10 });
    stubUrls();
    const { result } = renderHook(() => useAttachments());
    const files = [file("", "image/png"), file("bad.txt", "text/plain")];
    for (let i = 0; i < MAX_ATTACHMENTS; i++) {
      files.push(file(`${i}.jpg`, "image/jpeg"));
    }
    await act(() => result.current.add(files));
    expect(result.current.items).toHaveLength(MAX_ATTACHMENTS);
    expect(result.current.items[0].name).toBe("image.png");
    expect(result.current.items[1].name).toBe("0.jpg");
    // The first failure is the one reported.
    expect(result.current.error).toBe("attachNotImage");
    expect(result.current.busy).toBe(false);

    await act(() => result.current.add([file("x.png", "image/png")]));
    expect(result.current.error).toBe("attachTooMany");
    act(() => result.current.dismissError());
    expect(result.current.error).toBeNull();
  });

  it("refuses images beyond the total budget of one message", async () => {
    expect(MAX_TOTAL_BYTES).toBe(20 << 20);
    stubImages({ width: 10, height: 10 });
    stubUrls();
    const { result } = renderHook(() => useAttachments());
    const big = 3_500_000;
    const files = Array.from({ length: 6 }, (_, i) =>
      file(`${i}.png`, "image/png", big),
    );
    // A small one after the refused one still fits.
    files.push(file("small.png", "image/png"));
    await act(() => result.current.add(files));
    expect(result.current.items.map((it) => it.name)).toEqual([
      "0.png",
      "1.png",
      "2.png",
      "3.png",
      "4.png",
      "small.png",
    ]);
    expect(result.current.error).toBe("attachTotalTooLarge");
    const total = result.current.items.reduce((s, it) => s + it.blob.size, 0);
    expect(total).toBeLessThanOrEqual(MAX_TOTAL_BYTES);
  });

  it("revokes object URLs on remove, clear and unmount", async () => {
    stubImages({ width: 10, height: 10 });
    const { revoke } = stubUrls();
    const { result, unmount } = renderHook(() => useAttachments());
    await act(() =>
      result.current.add([
        file("a.png", "image/png"),
        file("b.png", "image/png"),
        file("c.png", "image/png"),
      ]),
    );
    const [a, b, c] = result.current.items;
    act(() => result.current.remove(a.id));
    expect(revoke).toHaveBeenCalledWith(a.url);
    expect(result.current.items.map((it) => it.name)).toEqual([
      "b.png",
      "c.png",
    ]);

    act(() => result.current.clear());
    expect(revoke).toHaveBeenCalledWith(b.url);
    expect(revoke).toHaveBeenCalledWith(c.url);
    expect(result.current.items).toEqual([]);

    await act(() => result.current.add([file("d.png", "image/png")]));
    const d = result.current.items[0];
    unmount();
    await waitFor(() => expect(revoke).toHaveBeenCalledWith(d.url));
  });

  it("shows reset images under URLs of its own and renews their ids", () => {
    const { create, revoke } = stubUrls();
    const a = new Blob([new Uint8Array(3)], { type: "image/png" });
    const b = new Blob([new Uint8Array(4)], { type: "image/jpeg" });
    const given = [
      { id: "ia", name: "a.png", blob: a },
      { id: "ib", name: "b.jpg", blob: b },
    ];
    const { result, unmount } = renderHook(() => useAttachments(), {
      reactStrictMode: true,
    });
    act(() => result.current.reset(given));
    const items = result.current.items;
    expect(items.map(({ id, name, blob }) => ({ id, name, blob }))).toEqual(
      given,
    );
    for (const it of items) {
      expect(create).toHaveBeenCalledWith(it.blob);
      expect(revoke).not.toHaveBeenCalledWith(it.url);
    }

    act(() => result.current.renewIds());
    const renewed = result.current.items;
    expect(renewed.map((it) => it.id)).not.toContain("ia");
    expect(renewed.map((it) => it.id)).not.toContain("ib");
    expect(new Set(renewed.map((it) => it.id)).size).toBe(2);
    // Same bytes, same preview.
    expect(renewed.map((it) => [it.blob, it.url])).toEqual(
      items.map((it) => [it.blob, it.url]),
    );
    unmount();
    for (const it of items) expect(revoke).toHaveBeenCalledWith(it.url);
  });
});
