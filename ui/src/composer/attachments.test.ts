import { act, renderHook, waitFor } from "@testing-library/react";

import { fixtureLines } from "../test/flowEvents";
import {
  fileName,
  MAX_ATTACHMENTS,
  MAX_BYTES,
  MAX_PDF_BYTES,
  MAX_TOTAL_BYTES,
  prepareFile,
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
  "application/pdf": ascii("%PDF-"),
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

// One fixture each for the browser, the server and the sidecar.
describe("shared attachment fixtures", () => {
  const fixture = (name: string) =>
    fixtureLines(name).map(
      (l) => JSON.parse(l) as { in: string; out: unknown },
    );

  it("keep the limits", () => {
    const limits = Object.fromEntries(
      fixture("attachments.jsonl").map((c) => [c.in, c.out]),
    );
    expect({
      maxBytes: MAX_BYTES,
      maxCount: MAX_ATTACHMENTS,
      maxPdfBytes: MAX_PDF_BYTES,
      maxTotalBytes: MAX_TOTAL_BYTES,
    }).toEqual(limits);
  });
});

describe("prepareFile", () => {
  it("gives a PDF through unchanged, without decoding it", async () => {
    const decode = vi.fn();
    vi.stubGlobal("createImageBitmap", decode);
    const f = file("spec.pdf", "application/pdf");
    expect(await prepareFile(f)).toBe(f);
    expect(decode).not.toHaveBeenCalled();
  });

  it("takes a PDF by its bytes, whatever its type claims", async () => {
    const decode = vi.fn();
    vi.stubGlobal("createImageBitmap", decode);
    for (const type of ["", "text/plain"]) {
      const f = file("spec.pdf", type, 16, MAGIC["application/pdf"]);
      const out = await prepareFile(f);
      expect(out).not.toBe(f);
      expect(out.type).toBe("application/pdf");
    }
    expect(decode).not.toHaveBeenCalled();
  });

  it("refuses a PDF above the limit", async () => {
    const f = file("big.pdf", "application/pdf", MAX_PDF_BYTES + 1);
    await expect(prepareFile(f)).rejects.toThrow("attachPdfTooLarge");
  });

  it("leaves text named x.pdf typed application/pdf to the image path", async () => {
    const decode = vi.fn(async () => {
      throw new DOMException("no", "InvalidStateError");
    });
    vi.stubGlobal("createImageBitmap", decode);
    const f = file("x.pdf", "application/pdf", 16, []);
    await expect(prepareFile(f)).rejects.toThrow("attachNotImage");
    expect(decode).toHaveBeenCalledTimes(1);
  });
});

describe("prepareImage", () => {
  it("passes a small accepted image through unchanged", async () => {
    const { close } = stubImages({ width: 800, height: 600 });
    const f = file("a.png", "image/png");
    expect(await prepareImage(f)).toBe(f);
    expect(close).toHaveBeenCalled();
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

  it("rejects a file that does not decode", async () => {
    stubImages({ width: 10, height: 10 });
    await expect(prepareImage(file("bad.txt", "text/plain"))).rejects.toThrow(
      "attachNotImage",
    );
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
});

describe("fileName", () => {
  const pdf = (name: string) => file(name, "application/pdf");

  it("keeps a PDF's .pdf, gives one where it is missing, and names a nameless one", () => {
    const kept = pdf("spec.pdf");
    expect(fileName(kept, kept)).toBe("spec.pdf");
    const claimed = pdf("report.txt");
    expect(fileName(claimed, claimed)).toBe("report.pdf");
    const bare = pdf("report");
    expect(fileName(bare, bare)).toBe("report.pdf");
    const nameless = pdf("");
    expect(fileName(nameless, nameless)).toBe("document.pdf");
  });

  it("names a PDF by its bytes whatever the file claims", () => {
    const f = file("spec.pdf", "text/plain", 16, MAGIC["application/pdf"]);
    expect(fileName(f, new Blob([f], { type: "application/pdf" }))).toBe(
      "spec.pdf",
    );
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

  it("counts a PDF into the count and the total, without a preview URL", async () => {
    stubImages({ width: 10, height: 10 });
    const { create, revoke } = stubUrls();
    const { result } = renderHook(() => useAttachments());
    const pdfs = Array.from({ length: MAX_ATTACHMENTS + 1 }, (_, i) =>
      file(`${i}.pdf`, "application/pdf"),
    );
    await act(() => result.current.add(pdfs));
    expect(result.current.items).toHaveLength(MAX_ATTACHMENTS);
    expect(result.current.error).toBe("attachTooMany");
    expect(result.current.items[0].mediaType).toBe("application/pdf");
    expect(result.current.items[0].url).toBeUndefined();
    expect(create).not.toHaveBeenCalled();

    act(() => result.current.clear());
    expect(revoke).not.toHaveBeenCalled();
    await act(() =>
      result.current.add([
        file("a.pdf", "application/pdf", MAX_PDF_BYTES),
        file("b.pdf", "application/pdf", MAX_PDF_BYTES),
      ]),
    );
    expect(result.current.items).toHaveLength(1);
    expect(result.current.error).toBe("attachTotalTooLarge");
  });
});
