/// <reference types="node" />
import { readFileSync } from "node:fs";
import { join } from "node:path";

import { fireEvent, render, screen, within } from "@testing-library/react";

import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { mk } from "../test/flowEvents";
import { foldEvents } from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";

const en = resources.en.timeline;

function show(events: TypedEvent[]) {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  render(
    <Timeline sessionId="s1" folded={foldEvents(state)} working={false} />,
  );
  fireEvent.click(screen.getByRole("button", { name: /^Worked for/ }));
}

const t = "t-1";
const turn = (events: TypedEvent[]): TypedEvent[] => [
  mk("turn.started", { messageId: "m" }, { seq: 1, turn: t }),
  ...events,
  mk(
    "turn.ended",
    { outcome: "completed", durationMs: 2000 },
    { seq: 99, turn: t },
  ),
];

// Nothing an agent emits is invisible (docs/events.md,
// "Pass-through: nothing an agent emits is swallowed").
describe("generic rows", () => {
  it("shows a provider message nobody maps by its name, its content on demand", () => {
    show(
      turn([
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: "system/workspace_indexed",
            raw: { type: "system", files: 1840 },
          },
          { seq: 2, turn: t },
        ),
        mk(
          "provider.passthrough",
          {
            provider: "claude",
            name: "system/large_report",
            raw: '{"type":"system","entries":[{"id":1,',
            rawTruncated: true,
          },
          { seq: 3, turn: t, parentTool: "toolu_p" },
        ),
      ]),
    );
    const r = screen.getByTestId("raw:2");
    expect(r).toHaveTextContent(`${en.passthrough} system/workspace_indexed`);
    const toggle = within(r).getByRole("button");
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(r.querySelector("pre")).toBeNull();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(r.querySelector("pre")?.textContent).toBe(
      JSON.stringify({ type: "system", files: 1840 }, null, 2),
    );
    expect(r).not.toHaveTextContent(en.rawTruncated);

    const cut = screen.getByTestId("raw:3");
    expect(cut).toHaveClass("nested");
    fireEvent.click(within(cut).getByRole("button"));
    expect(cut.querySelector("pre")?.textContent).toBe(
      '{"type":"system","entries":[{"id":1,',
    );
    expect(cut).toHaveTextContent(en.rawTruncated);
    fireEvent.click(within(cut).getByRole("button"));
    expect(cut.querySelector("pre")).toBeNull();
  });

  it("shows a tool nobody knows with its name, input and result", () => {
    show(
      turn([
        mk(
          "tool.started",
          {
            toolId: "u1",
            name: "Workbench",
            kind: "other",
            input: { action: "profile" },
          },
          { seq: 2, turn: t },
        ),
        mk(
          "tool.finished",
          { toolId: "u1", status: "ok", rawResult: { hot: ["a.go"] } },
          { seq: 3, turn: t },
        ),
        mk(
          "tool.started",
          {
            toolId: "u2",
            name: "Sketch",
            kind: "other",
            input: '{"shape":"ci',
            inputTruncated: true,
          },
          { seq: 4, turn: t },
        ),
        mk(
          "tool.finished",
          { toolId: "u2", status: "error", output: "no canvas" },
          { seq: 5, turn: t },
        ),
        // Known tools keep their plain row.
        mk(
          "tool.started",
          { toolId: "u3", name: "Read", kind: "read", path: "a.go", input: {} },
          { seq: 6, turn: t },
        ),
      ]),
    );
    const u1 = screen.getByTestId("tool:u1");
    expect(u1).toHaveTextContent(`${en.verbs.other} Workbench`);
    fireEvent.click(within(u1).getByRole("button"));
    const blocks = [...u1.querySelectorAll("pre")].map((p) => p.textContent);
    expect(blocks).toEqual([
      JSON.stringify({ action: "profile" }, null, 2),
      JSON.stringify({ hot: ["a.go"] }, null, 2),
    ]);
    expect(u1).toHaveTextContent(en.rawInput);
    expect(u1).toHaveTextContent(en.rawResult);

    const u2 = screen.getByTestId("tool:u2");
    expect(u2).toHaveTextContent(en.toolFailed);
    fireEvent.click(within(u2).getByRole("button"));
    expect([...u2.querySelectorAll("pre")].map((p) => p.textContent)).toEqual([
      '{"shape":"ci',
      "no canvas",
    ]);
    expect(u2).toHaveTextContent(en.rawTruncated);

    expect(
      within(screen.getByTestId("tool:u3")).queryByRole("button"),
    ).toBeNull();
  });
});

// Every notice code an adapter or flowd emits has a sentence (docs/events.md,
// "Notice codes"): none shows as a raw code.
describe("notice texts", () => {
  const doc = readFileSync(
    join(process.cwd(), "..", "docs", "events.md"),
    "utf8",
  );
  const section = doc.split("\n## Notice codes\n")[1]?.split("\n## ")[0] ?? "";
  const codes = section
    .split("\n")
    .filter((line) => line.startsWith("| `"))
    // The first column, which may hold two codes.
    .flatMap((line) => [...line.split("|")[1].matchAll(/`([^`]+)`/g)])
    .map((match) => match[1])
    // A marker for the host: readers show no row for it.
    .filter((code) => code !== "provider_session");

  it("finds the codes in the table", () => {
    expect(codes.length).toBeGreaterThanOrEqual(28);
  });

  it.each(codes)("%s", (code) => {
    const state = reduceStream(emptyStream, {
      type: "event",
      event: mk(
        "notice",
        { code, level: "warning", params: { reason: "withdrawn" } },
        { seq: 1 },
      ),
    });
    render(
      <Timeline sessionId="s1" folded={foldEvents(state)} working={false} />,
    );
    const text = (en.notices as Record<string, string>)[code];
    expect(text).toBeTruthy();
    expect(screen.getByText(text)).toBeInTheDocument();
  });
});

describe("rate limit warning text", () => {
  const type = { rateLimitType: "seven_day" };
  const resetsAt = "1796986800";
  const utilization = "0.78";
  const plain = en.notices.rate_limit_warning;
  const cases: [string, Record<string, string> | undefined, string][] = [
    [
      "all params",
      { ...type, resetsAt, utilization },
      "Weekly limit: 78% used, resets 11.12.2026, 12:00.",
    ],
    ["no params", undefined, plain],
    [
      "garbage values",
      { ...type, resetsAt: "soon", utilization: "NaN" },
      "Weekly limit: almost used up.",
    ],
  ];
  it.each(cases)("%s", (_, params, text) => {
    const state = reduceStream(emptyStream, {
      type: "event",
      event: mk(
        "notice",
        { code: "rate_limit_warning", level: "warning", params },
        { seq: 1 },
      ),
    });
    render(
      <Timeline sessionId="s1" folded={foldEvents(state)} working={false} />,
    );
    expect(screen.getByText(text)).toBeInTheDocument();
  });
});
