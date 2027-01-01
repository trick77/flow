import { loadHistory } from "../test/loadHistory";
import { sandboxBusy } from "./sandboxLoad";

describe("sandboxBusy", () => {
  it.each([
    [
      "the mean above the threshold, one calm minute in it",
      [0, ...Array(14).fill(95)],
      true,
    ],
    ["the mean at the threshold", Array(15).fill(70), false],
    [
      "busy before the window alone",
      [...Array(30).fill(95), ...Array(15).fill(10)],
      false,
    ],
    [
      "calm before the window",
      [...Array(40).fill(0), ...Array(15).fill(95)],
      true,
    ],
    ["too few samples", Array(11).fill(95), false],
  ])("%s", (_, cpu: number[], want) => {
    expect(sandboxBusy(loadHistory(cpu))).toBe(want);
  });
});
