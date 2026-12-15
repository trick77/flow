import { render, screen } from "@testing-library/react";

import { ReleaseResult, runId } from "./ReleaseResult";

const RUN = "https://github.com/acme/app/actions/runs/48876781539";

describe("ReleaseResult", () => {
  // The fixtures are stamped 2026-12-12: a stamp of today reads as its time
  // of day only.
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ["Date"] });
    vi.setSystemTime(new Date("2026-12-12T12:00:00Z"));
  });
  afterEach(() => vi.useRealTimers());

  it("shows the version large, that the command ended ok, its start and run", () => {
    const { container } = render(
      <ReleaseResult
        release={{ at: "2026-12-12T21:12:00Z", run: RUN, version: "0.0.9" }}
      />,
    );
    expect(container.querySelector(".rs-ver")).toHaveTextContent("0.0.9");
    expect(screen.getByText("release command ok")).toBeInTheDocument();
    expect(container).toHaveTextContent(/started \d\d:\d\d/);
    const link = screen.getByRole("link", { name: "run 48876781539" });
    expect(link).toHaveAttribute("href", RUN);
    expect(link).toHaveAttribute("target", "_blank");
  });

  it("stands on the command's result without a version", () => {
    const { container } = render(
      <ReleaseResult release={{ at: "2026-12-12T21:12:00Z", run: RUN }} />,
    );
    expect(container.querySelector(".rs-ver")).toBeNull();
    expect(screen.getByText("release command ok")).toBeInTheDocument();
    expect(
      screen.getByRole("link", { name: "run 48876781539" }),
    ).toBeInTheDocument();
  });

  it("says a tag on origin made the release, not a command", () => {
    const { container } = render(
      <ReleaseResult
        release={{
          at: "2026-12-12T21:12:00Z",
          version: "0.1.237",
          tagged: true,
        }}
      />,
    );
    expect(container.querySelector(".rs-ver")).toHaveTextContent("0.1.237");
    expect(screen.getByText("tag found on origin")).toBeInTheDocument();
    expect(container).toHaveTextContent(/found \d\d:\d\d/);
    expect(container).not.toHaveTextContent("release command ok");
    expect(container).not.toHaveTextContent("started");
  });

  it("has no link without a run", () => {
    render(<ReleaseResult release={{ at: "2026-12-12T21:12:00Z" }} />);
    expect(screen.queryByRole("link")).not.toBeInTheDocument();
  });

  it("reads the run's id from its address", () => {
    expect(runId(`${RUN}/`)).toBe("48876781539");
  });
});
