import { fireEvent, render, screen } from "@testing-library/react";

import i18n from "../i18n";
import { course as en } from "../i18n/locales/en/course";
import { BuildChoice, buildTrail } from "./BuildChoice";

const t = i18n.getFixedT(null, "course");
const at = "2026-12-13T10:00:00Z";
const spec = {
  kind: "spec" as const,
  specApprovedAt: at,
  status: "done" as const,
};
const choice = { choice: <p>choice</p> };

describe("buildTrail", () => {
  it("waits with the choice while the spec is ready", () => {
    const tr = buildTrail(spec, t, choice);
    expect(tr?.state).toBe("wait");
    expect(tr?.fact).toBe(en.build.wait);
    render(tr?.body);
    expect(screen.getByText("choice")).toBeInTheDocument();
  });

  it("is still to come while a plan waits, and before the approval", () => {
    for (const s of [
      { ...spec, status: "plan" as const },
      { ...spec, specApprovedAt: undefined },
    ]) {
      const tr = buildTrail(s, t, choice);
      expect(tr).toMatchObject({ state: "pending", fact: en.build.later });
      expect(tr?.body).toBeUndefined();
    }
  });

  it("names the build once built, no choice", () => {
    const tr = buildTrail({ ...spec, builtBy: "b" }, t, {
      ...choice,
      buildTitle: "Merge guard",
    });
    expect(tr).toMatchObject({ state: "done", fact: "Built in Merge guard" });
    expect(tr?.body).toBeUndefined();
  });

  it("says where a revision's plan goes, never a choice", () => {
    const open = buildTrail({ ...spec, revisionOf: "b" }, t, choice);
    expect(open).toMatchObject({ state: "pending", fact: en.build.willSend });
    expect(open?.body).toBeUndefined();
    const sent = buildTrail(
      { ...spec, revisionOf: "b", revisionSentAt: at },
      t,
      choice,
    );
    expect(sent).toMatchObject({ state: "done", fact: en.build.sent, at });
  });
});

describe("BuildChoice", () => {
  it("offers two ways, each starting its own", () => {
    const onStart = vi.fn();
    render(<BuildChoice onStart={onStart} />);
    expect(screen.getAllByRole("button")).toHaveLength(2);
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

  it("starts nothing while the spec session works, and says why", () => {
    const onStart = vi.fn();
    render(<BuildChoice onStart={onStart} busy />);
    const buttons = screen.getAllByRole("button");
    expect(buttons).toHaveLength(2);
    for (const b of buttons) {
      expect(b).toBeDisabled();
      expect(b).toHaveAccessibleDescription(en.build.busy);
    }
    fireEvent.click(buttons[0]);
    expect(onStart).not.toHaveBeenCalled();
    expect(screen.getByRole("status")).toHaveTextContent(en.build.busy);
  });
});
