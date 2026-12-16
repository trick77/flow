import { fireEvent, render, screen, within } from "@testing-library/react";

import type { CourseUnit } from "../../api/types.gen";
import { OpenUnit } from "../../timeline/reveal";
import { MainSession, OpenSession } from "../../timeline/SessionLink";
import { unitLabel, UnitsResult } from "./UnitsResult";

const unit = (id: string, more: Partial<CourseUnit> = {}): CourseUnit => ({
  id,
  step: "units",
  state: "done",
  at: "2026-12-12T17:09:00Z",
  ...more,
});

const rows = () => screen.getAllByRole("row");
const cells = (row: HTMLElement) =>
  within(row)
    .getAllByRole("cell")
    .map((c) => c.textContent);

describe("unitLabel", () => {
  it("takes a short code before a colon, else none", () => {
    expect(unitLabel("ZH: Zurich rate table")).toEqual({
      code: "ZH",
      title: "Zurich rate table",
    });
    expect(unitLabel("Unit 1: sort key")).toEqual({
      title: "Unit 1: sort key",
    });
    expect(unitLabel("verylongcode: x")).toEqual({ title: "verylongcode: x" });
    expect(unitLabel(undefined)).toEqual({ title: "" });
  });
});

describe("UnitsResult", () => {
  it("lists every unit with code, title and figures, and the total once all are done", () => {
    render(
      <UnitsResult
        total={10_740_000}
        units={[
          unit("a", {
            title: "ZH: Zurich",
            files: 6,
            added: 1412,
            removed: 4,
            ms: 2_892_000,
          }),
          unit("b", {
            title: "sidebar sort",
            files: 3,
            added: 283,
            ms: 60_000,
          }),
        ]}
      />,
    );
    const r = rows();
    expect(r).toHaveLength(4);
    expect(
      within(r[0])
        .getAllByRole("columnheader")
        .map((c) => c.textContent),
    ).toEqual(["", "Unit", "Title", "Files", "Lines", "Time"]);
    expect(cells(r[1])).toEqual(["", "ZH", "Zurich", "6", "+1'412", "48m 12s"]);
    expect(cells(r[2])).toEqual([
      "",
      "U2",
      "sidebar sort",
      "3",
      "+283",
      "1m 00s",
    ]);
    expect(cells(r[3])).toEqual(["", "", "2 units", "9", "+1'695", "2h 59m"]);
  });

  it("shows no figures for a running unit and counts the done ones", () => {
    const { container } = render(
      <UnitsResult
        units={[
          unit("a", { title: "ZH: Zurich", files: 6, added: 412, ms: 1000 }),
          unit("b", { title: "UR: Uri", state: "running" }),
          unit("c", {
            title: "SZ: Schwyz",
            state: "failed",
            files: 1,
            added: 2,
            ms: 5000,
          }),
        ]}
      />,
    );
    const r = rows();
    expect(cells(r[2])).toEqual(["", "UR", "Uri", "", "", ""]);
    expect(r[2]).toHaveClass("rs-runr");
    expect(r[3]).toHaveClass("failed");
    expect(cells(r[4])).toEqual(["", "", "1 of 3 done", "6", "+412", ""]);
    expect(
      container.querySelectorAll("svg circle[fill='#d9534f']"),
    ).toHaveLength(1);
  });

  it("puts a dash for a started session's figures and says the sums are what was seen", () => {
    render(
      <UnitsResult
        units={[
          unit("a", { title: "ZH: Zurich", files: 6, added: 412, ms: 1000 }),
          unit("s", { title: "BE: Bern", session: true, ms: 2000 }),
        ]}
      />,
    );
    const r = rows();
    expect(cells(r[2])).toEqual(["", "BE", "Bern", "–", "–", "2s"]);
    expect(cells(r[3])).toEqual(["", "", "2 units · seen", "6", "+412", ""]);
  });

  it("opens a unit as the sidebar does: a subagent's call in the build, a session's page", () => {
    const openUnit = vi.fn();
    const openSession = vi.fn();
    render(
      <OpenUnit.Provider value={openUnit}>
        <OpenSession.Provider value={openSession}>
          <UnitsResult
            sessionId="build"
            units={[
              unit("toolu_1", { title: "ZH: Zurich" }),
              unit("kid", { title: "BE: Bern", session: true }),
            ]}
          />
        </OpenSession.Provider>
      </OpenUnit.Provider>,
    );
    // The cells read as before: the title is the button's text.
    expect(cells(rows()[1])).toEqual(["", "ZH", "Zurich", "0", "+0", ""]);
    fireEvent.click(screen.getByRole("button", { name: "Zurich" }));
    expect(openUnit).toHaveBeenCalledWith("build", "toolu_1");
    expect(openSession).not.toHaveBeenCalled();
    fireEvent.click(screen.getByRole("button", { name: "Bern" }));
    expect(openSession).toHaveBeenCalledWith("kid");
    expect(openUnit).toHaveBeenCalledTimes(1);
  });

  it("opens nothing without a way to: plain titles", () => {
    render(<UnitsResult units={[unit("a", { title: "ZH: Zurich" })]} />);
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("leaves a unit session no longer listed plain", () => {
    render(
      <MainSession.Provider value={() => undefined}>
        <OpenSession.Provider value={vi.fn()}>
          <UnitsResult
            sessionId="build"
            units={[unit("kid", { title: "BE: Bern", session: true })]}
          />
        </OpenSession.Provider>
      </MainSession.Provider>,
    );
    expect(screen.queryByRole("button")).toBeNull();
  });

  it("has no total while none is done, and nothing without units", () => {
    const { container, rerender } = render(
      <UnitsResult
        units={[unit("a", { state: "running", title: "UR: Uri" })]}
      />,
    );
    expect(rows()).toHaveLength(2);
    rerender(<UnitsResult units={[]} />);
    expect(container).toBeEmptyDOMElement();
  });
});
