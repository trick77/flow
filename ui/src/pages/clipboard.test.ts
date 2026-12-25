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

  it("falls back to execCommand without the API", async () => {
    exec.mockReturnValue(true);
    await expect(copyText("x")).resolves.toBe(true);
    expect(exec).toHaveBeenCalledWith("copy");
    expect(document.querySelector("textarea")).toBeNull();
  });
});
