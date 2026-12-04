import { fireEvent, render, screen, within } from "@testing-library/react";

import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { mk } from "../test/flowEvents";
import { foldEvents } from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";

const en = resources.en.timeline;

function show(events: TypedEvent[], working = false) {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  render(
    <Timeline sessionId="s1" folded={foldEvents(state)} working={working} />,
  );
}

const started = (id: string, seq: number, command: string) =>
  mk(
    "tool.started",
    { toolId: id, name: "Bash", kind: "bash", command, origin: "user" },
    { seq, ts: "2026-11-26T12:00:00Z" },
  );

const shellGroups = () => screen.getAllByRole("group", { name: en.shellLabel });

describe("the owner's shell commands", () => {
  it("shows the command and its short output open, no exit code on 0", () => {
    const out = "a\nb\nc\nd\ne\nf\n";
    show([
      started("shell-1", 1, "ls -la"),
      mk(
        "tool.finished",
        {
          toolId: "shell-1",
          status: "ok",
          output: out,
          result: { exitCode: 0 },
        },
        { seq: 2 },
      ),
    ]);
    const [row] = shellGroups();
    expect(within(row).getByText("ls -la")).toBeInTheDocument();
    const toggle = within(row).getByRole("button", {
      name: "Output, 6 lines",
    });
    expect(toggle).toHaveAttribute("aria-expanded", "true");
    expect(row.querySelector("pre")?.textContent).toBe(out);
    expect(within(row).queryByText(/^exit /)).toBeNull();
    // Not folded into an activity group.
    expect(screen.queryByRole("button", { name: /^Worked for/ })).toBeNull();
  });

  it("shows a failing command's exit code and collapses long output", () => {
    const out = Array.from({ length: 30 }, (_, i) => `line ${i}`).join("\n");
    show([
      started("shell-2", 1, "make check"),
      mk(
        "tool.finished",
        {
          toolId: "shell-2",
          status: "error",
          output: out,
          result: { exitCode: 2 },
        },
        { seq: 2 },
      ),
    ]);
    const [row] = shellGroups();
    expect(within(row).getByText("exit 2")).toHaveClass("bad");
    const toggle = within(row).getByRole("button", {
      name: "Output, 30 lines",
    });
    expect(toggle).toHaveAttribute("aria-expanded", "false");
    expect(row.querySelector("pre")).toBeNull();
    fireEvent.click(toggle);
    expect(row.querySelector("pre")?.textContent).toBe(out);
  });

  it("says killed for an interrupted command", () => {
    show([
      started("shell-3", 1, "sleep 100"),
      mk(
        "tool.finished",
        { toolId: "shell-3", status: "interrupted", result: { exitCode: 143 } },
        { seq: 2 },
      ),
    ]);
    const [row] = shellGroups();
    expect(within(row).getByText(en.shellKilled)).toBeInTheDocument();
    expect(within(row).queryByText(/^exit /)).toBeNull();
  });

  it("spins while it runs, with no turn running", () => {
    show([started("shell-4", 1, "npm test")]);
    const [row] = shellGroups();
    expect(
      within(row).getByRole("img", { name: en.shellRunning }),
    ).toBeInTheDocument();
  });
});
