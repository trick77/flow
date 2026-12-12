import { copyText } from "./clipboard";

describe("copyText", () => {
  const exec = vi.fn<(cmd: string) => boolean>();

  beforeEach(() => {
    exec.mockReset();
    Object.defineProperty(document, "execCommand", {
      value: exec,
      configurable: true,
      writable: true,
    });
  });

  afterEach(() => {
    Reflect.deleteProperty(navigator, "clipboard");
  });

  it("uses the Clipboard API where it exists", async () => {
    const write = vi.fn(async () => undefined);
    Object.defineProperty(navigator, "clipboard", {
      value: { writeText: write },
      configurable: true,
    });
    await expect(copyText("ABCD-1234")).resolves.toBe(true);
    expect(write).toHaveBeenCalledWith("ABCD-1234");
    expect(exec).not.toHaveBeenCalled();
  });

  it("falls back to execCommand without the API", async () => {
    exec.mockReturnValue(true);
    await expect(copyText("x")).resolves.toBe(true);
    expect(exec).toHaveBeenCalledWith("copy");
    expect(document.querySelector("textarea")).toBeNull();
  });
});
