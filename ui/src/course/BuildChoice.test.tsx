import { fireEvent, render, screen } from "@testing-library/react";

import "../i18n";
import { course as en } from "../i18n/locales/en/course";
import { BuildChoice, buildWaits } from "./BuildChoice";

const at = "2026-12-13T10:00:00Z";
const spec = {
  kind: "spec" as const,
  specApprovedAt: at,
  status: "done" as const,
};

describe("buildWaits", () => {
  it("waits on the choice while the spec is ready", () => {
    expect(buildWaits(spec, false)).toBe(true);
  });

  it("offers no choice while the approval's turn runs", () => {
    expect(buildWaits(spec, true)).toBe(false);
  });

  it("is still to come while a plan or question waits, and before the approval", () => {
    expect(buildWaits({ ...spec, status: "plan" }, false)).toBe(false);
    expect(buildWaits({ ...spec, status: "question" }, false)).toBe(false);
    expect(buildWaits({ ...spec, specApprovedAt: undefined }, false)).toBe(
      false,
    );
  });

  it("never waits once built, nor in a revision", () => {
    expect(buildWaits({ ...spec, builtBy: "b" }, false)).toBe(false);
    expect(buildWaits({ ...spec, revisionOf: "b" }, false)).toBe(false);
  });
});

describe("BuildChoice", () => {
  it("offers two ways, the orchestrated one picked, and starts the pick", () => {
    const onStart = vi.fn();
    render(<BuildChoice onStart={onStart} />);
    const [first, second] = screen.getAllByRole("radio");
    expect(first).toHaveAccessibleName(
      `${en.build.orchestrated}${en.build.orchestratedText}`,
    );
    expect(first).toBeChecked();
    const start = screen.getByRole("button", { name: en.build.start });
    fireEvent.click(start);
    fireEvent.click(second);
    fireEvent.click(start);
    expect(onStart.mock.calls).toEqual([["orchestrated"], ["simple"]]);
  });
});
