import {
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from "@testing-library/react";

import { loadCatalog, resetCatalog } from "../composer/catalog";
import type { TypedEvent } from "../contract/events.gen";
import { resources } from "../i18n/resources";
import { mk } from "../test/flowEvents";
import { json, routeFetch } from "../test/routeFetch";
import { foldEvents } from "./fold";
import { emptyStream, reduceStream, type StreamState } from "./state";
import { Timeline } from "./Timeline";

const en = resources.en.timeline;

// The groups read the agent catalog: loaded before each test, so its fetch
// stays out of the calls a test counts.
beforeEach(async () => {
  resetCatalog();
  vi.stubGlobal(
    "fetch",
    vi.fn(async () => json(200, { providers: [], modes: [] })),
  );
  await loadCatalog();
  vi.unstubAllGlobals();
});
afterEach(() => resetCatalog());

function show(events: TypedEvent[], working = false) {
  const state = events.reduce<StreamState>(
    (acc, event) => reduceStream(acc, { type: "event", event }),
    emptyStream,
  );
  render(
    <Timeline
      sessionId="view-1"
      folded={foldEvents(state)}
      working={working}
    />,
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

  describe("stopping one command", () => {
    afterEach(() => vi.unstubAllGlobals());

    const run = (id: string, seq: number, command: string, cmd: string) => ({
      ...started(id, seq, command),
      cmd,
    });
    const exited = (detached?: boolean) =>
      mk(
        "tool.finished",
        {
          toolId: "shell-5",
          status: "ok",
          output: "a\nb\nc\n",
          result: { exitCode: 0 },
          ...(detached ? { detached } : {}),
        },
        { seq: 2 },
      );

    it("shows leftovers in the background and stops just that run", async () => {
      const calls = routeFetch({
        "POST /api/sessions/view-1/interrupt": new Response(null, {
          status: 204,
        }),
      });
      show([run("shell-5", 1, "npm run dev &", "run-5"), exited(true)]);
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

    it("shows an error the stop met", async () => {
      routeFetch({
        "POST /api/sessions/view-1/interrupt": json(501, {
          code: "not_implemented",
        }),
      });
      show([run("shell-5", 1, "npm run dev &", "run-5"), exited(true)]);
      const [row] = shellGroups();
      fireEvent.click(
        within(row).getByRole("button", { name: "Stop npm run dev &" }),
      );
      expect(await within(row).findByRole("alert")).toBeInTheDocument();
    });

    it("drops dot and stop once the leftovers ended", () => {
      show([
        run("shell-5", 1, "npm run dev &", "run-5"),
        exited(true),
        mk(
          "tool.finished",
          {
            toolId: "shell-5",
            status: "interrupted",
            output: "a\nb\nc\n",
            result: { exitCode: 0 },
          },
          { seq: 3 },
        ),
      ]);
      const [row] = shellGroups();
      expect(within(row).queryByText(en.shellBackground)).toBeNull();
      expect(within(row).queryByRole("button", { name: /^Stop / })).toBeNull();
      expect(within(row).getByText(en.shellKilled)).toBeInTheDocument();
    });

    it("says killed for leftovers a host restart ended", () => {
      show([
        run("shell-5", 1, "npm run dev &", "run-5"),
        exited(true),
        mk("session.resumed", { reason: "host_restart" }, { seq: 3 }),
      ]);
      const [row] = shellGroups();
      expect(within(row).queryByText(en.shellBackground)).toBeNull();
      expect(within(row).queryByRole("button", { name: /^Stop / })).toBeNull();
      expect(within(row).getByText(en.shellKilled)).toBeInTheDocument();
    });

    it("offers no stop after a plain exit", () => {
      show([run("shell-5", 1, "ls", "run-5"), exited()]);
      const [row] = shellGroups();
      expect(within(row).queryByText(en.shellBackground)).toBeNull();
      expect(within(row).queryByRole("button", { name: /^Stop / })).toBeNull();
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
