import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import type { ToolFinished, TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { mk } from "../test/flowEvents";
import { routeFetch } from "../test/routeFetch";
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
    <Timeline sessionId="view-1" folded={foldEvents(state)} working={false} />,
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
  it("shows the command and its short output open, exit 0 in the head", () => {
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
    const status = within(row).getByText("exit 0");
    expect(status).not.toHaveClass("bad");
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

  // A zero exit code is dropped on the wire: the result comes empty; a
  // denied command must never claim exit 0.
  it.each<[Omit<ToolFinished, "toolId">, string, boolean]>([
    [
      { status: "ok", output: "", result: {}, durationMs: 3900 },
      "exit 0 · 3s",
      false,
    ],
    [{ status: "ok", output: "", durationMs: 41000 }, "done · 41s", false],
    [{ status: "interrupted", durationMs: 40000 }, "killed · 40s", true],
    [{ status: "denied", result: {}, durationMs: 1000 }, "denied · 1s", true],
  ])("says how a command ended: %o -> %s", (data, want, bad) => {
    show([
      started("shell-7", 1, "gh pr merge 1"),
      mk("tool.finished", { toolId: "shell-7", ...data }, { seq: 2 }),
    ]);
    const [row] = shellGroups();
    const status = within(row).getByText(want);
    if (bad) expect(status).toHaveClass("bad");
    else expect(status).not.toHaveClass("bad");
  });

  describe("stopping one command", () => {
    afterEach(() => vi.unstubAllGlobals());

    const run = (id: string, seq: number, command: string, cmd: string) => ({
      ...started(id, seq, command),
      cmd,
    });

    it("shows leftovers in the background and stops just that run", async () => {
      const calls = routeFetch({
        "POST /api/sessions/view-1/interrupt": new Response(null, {
          status: 204,
        }),
      });
      show([
        run("shell-5", 1, "npm run dev &", "run-5"),
        mk(
          "tool.finished",
          {
            toolId: "shell-5",
            status: "ok",
            output: "a\nb\nc\n",
            result: { exitCode: 0 },
            detached: true,
          },
          { seq: 2 },
        ),
      ]);
      const [row] = shellGroups();
      expect(within(row).getByText(en.shellBackground)).toBeInTheDocument();
      expect(
        within(row).queryByRole("img", { name: en.shellRunning }),
      ).toBeNull();
      // Output stays as for any finished command.
      expect(row.querySelector("pre")?.textContent).toBe("a\nb\nc\n");
      const stop = within(row).getByRole("button", {
        name: "Stop npm run dev &",
      });
      fireEvent.click(stop);
      expect(stop).toBeDisabled();
      await waitFor(() => expect(stop).toBeEnabled());
      expect(calls).toEqual([
        {
          method: "POST",
          url: "/api/sessions/view-1/interrupt",
          body: { shells: true, runId: "run-5" },
        },
      ]);
    });

    it("stops a running command where it is", async () => {
      const calls = routeFetch({
        "POST /api/sessions/view-1/interrupt": new Response(null, {
          status: 204,
        }),
      });
      show([run("shell-6", 1, "sleep 60", "run-6")]);
      const [row] = shellGroups();
      expect(
        within(row).getByRole("img", { name: en.shellRunning }),
      ).toBeInTheDocument();
      fireEvent.click(
        within(row).getByRole("button", { name: "Stop sleep 60" }),
      );
      await waitFor(() => expect(calls).toHaveLength(1));
      expect(calls[0].body).toEqual({ shells: true, runId: "run-6" });
    });
  });
});
