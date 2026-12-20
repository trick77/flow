import { fireEvent, render, screen } from "@testing-library/react";

import i18n from "../i18n";
import { course as en } from "../i18n/locales/en/course";
import { SEP } from "../i18n/middot";
import { BuildChoice, buildFoot, buildWaits } from "./BuildChoice";

const t = i18n.getFixedT(null, "course");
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

describe("buildFoot", () => {
  it("names the build once built", () => {
    expect(buildFoot({ ...spec, builtBy: "b" }, t, "Merge guard")).toBe(
      "Built in Merge guard",
    );
    expect(buildFoot({ ...spec, builtBy: "b" }, t)).toBe(en.build.built);
  });

  it("names the model the build runs on after a middot", () => {
    expect(
      buildFoot({ ...spec, builtBy: "b" }, t, "Merge guard", "Opus 5.5"),
    ).toBe(`Built in Merge guard${SEP}Opus 5.5`);
  });

  it("says where a revision's plan goes, sent or not", () => {
    expect(buildFoot({ ...spec, revisionOf: "b" }, t)).toBe(en.build.willSend);
    expect(buildFoot({ ...spec, revisionOf: "b", revisionSentAt: at }, t)).toBe(
      en.build.sent,
    );
  });

  it("says nothing of a spec still to build", () => {
    expect(buildFoot(spec, t)).toBeUndefined();
    expect(buildFoot({ ...spec, kind: "build" }, t)).toBeUndefined();
  });
});

describe("BuildChoice", () => {
  it("offers two ways, each starting its own", () => {
    const onStart = vi.fn();
    render(<BuildChoice onStart={onStart} />);
    const buttons = screen.getAllByRole("button");
    expect(buttons).toHaveLength(2);
    // The orchestrated way comes first and is the default.
    expect(buttons[0]).toHaveAccessibleName(
      `${en.build.start}: ${en.build.orchestrated}`,
    );
    expect(buttons[0]).toHaveClass("primary");
    expect(buttons[1]).not.toHaveClass("primary");
    fireEvent.click(
      screen.getByRole("button", {
        name: `${en.build.start}: ${en.build.simple}`,
      }),
    );
    fireEvent.click(
      screen.getByRole("button", {
        name: `${en.build.start}: ${en.build.orchestrated}`,
      }),
    );
    expect(onStart.mock.calls).toEqual([["simple"], ["orchestrated"]]);
  });
});
