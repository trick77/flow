import { render } from "@testing-library/react";

import { MergeResult } from "./MergeResult";

// toHaveTextContent reads the en spaces around a middot as plain ones.
const S = " · ";

describe("MergeResult", () => {
  // The fixtures are stamped 2026-12-12: a stamp of today reads as its time
  // of day only.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-12T12:00:00Z"));
  });
  afterEach(() => vi.useRealTimers());

  it("names the open pull request, its branch, commits and the gate", () => {
    const { container } = render(
      <MergeResult
        gated
        pull={{
          number: 20,
          title: "Stage C3",
          branch: "cantons-3",
          base: "master",
          commits: 14,
        }}
      />,
    );
    expect(container.querySelector(".rs-txt")).toHaveTextContent(
      "#20 Stage C3",
    );
    expect(container.querySelector(".rs-tail")).toHaveTextContent(
      `cantons-3 → master${S}14 commits${S}gate passed`,
    );
    expect(container).not.toHaveTextContent(/checks green/);
  });

  it("says how and when it was merged", () => {
    const { container, rerender } = render(
      <MergeResult
        gated
        pull={{
          number: 20,
          branch: "cantons-3",
          base: "master",
          commits: 14,
          method: "rebase",
          mergedAt: "2026-12-12T21:11:08Z",
        }}
      />,
    );
    expect(container.querySelector(".rs-tail")).toHaveTextContent(
      new RegExp(
        `^cantons-3 → master${S}14 commits${S}merged by rebase \\d\\d:\\d\\d$`,
      ),
    );
    rerender(
      <MergeResult
        gated
        pull={{ number: 20, mergedAt: "2026-12-12T21:11:08Z" }}
      />,
    );
    expect(container.querySelector(".rs-tail")).toHaveTextContent(
      /^merged \d\d:\d\d$/,
    );
  });

  it("says the gate passed only once it did, and leaves out what it does not know", () => {
    const { container } = render(
      <MergeResult gated={false} pull={{ number: 7, branch: "x" }} />,
    );
    expect(container.querySelector(".rs-txt")).toHaveTextContent(/^#7$/);
    expect(container.querySelector(".rs-tail")).toBeNull();
  });
});
