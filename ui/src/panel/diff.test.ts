import { clampWidth, numberHunk, PANEL_DEFAULT, PANEL_MIN } from "./diff";

describe("numberHunk", () => {
  it("numbers context on both sides, removals old, additions new", () => {
    const rows = numberHunk({
      header: "@@ -10,4 +10,5 @@",
      oldStart: 10,
      oldLines: 4,
      newStart: 10,
      newLines: 5,
      lines: [" a", "-b", "+B", "+C", "", " d", "\\ No newline at end of file"],
    });
    expect(rows).toEqual([
      { kind: "ctx", old: 10, new: 10, text: "a" },
      { kind: "del", old: 11, text: "b" },
      { kind: "add", new: 11, text: "B" },
      { kind: "add", new: 12, text: "C" },
      { kind: "ctx", old: 12, new: 13, text: "" },
      { kind: "ctx", old: 13, new: 14, text: "d" },
      { kind: "note", text: "\\ No newline at end of file" },
    ]);
  });
});

describe("panel width", () => {
  it("clamps stored widths so the timeline keeps 420 px, the default for junk", () => {
    expect(clampWidth("junk", 1078)).toBe(PANEL_DEFAULT);
    expect(clampWidth("540", 1078)).toBe(540);
    expect(clampWidth(100, 1078)).toBe(PANEL_MIN);
    expect(clampWidth(5000, 1078)).toBe(658);
  });
});
