import { act, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import type { BackgroundTask } from "../timeline/fold";
import { OUTPUT_PAGES, OUTPUT_POLL_MS, TaskOutputView } from "./TaskOutput";

const en = resources.en.composer;
const PATH = "GET /api/sessions/s1/tasks/t1/output";

const task: BackgroundTask = {
  taskId: "t1",
  rowKey: "r1",
  kind: "shell",
  label: "Dev server",
  command: "npm run dev",
  hasOutput: true,
};

// slice answers one read: bytes from offset, the file's size after them.
function slice(bytes: Uint8Array, offset: number, truncated = false): Answer {
  return json(200, {
    data: Buffer.from(bytes).toString("base64"),
    offset,
    size: offset + bytes.length,
    truncated,
  });
}

// page answers one read of a file that is size bytes long by now.
function page(text: string, offset: number, size: number): Answer {
  return json(200, {
    data: Buffer.from(text).toString("base64"),
    offset,
    size,
    truncated: false,
  });
}

const enc = (s: string) => new TextEncoder().encode(s);

function view(running = true) {
  return (
    <TaskOutputView
      sessionId="s1"
      task={task}
      running={running}
      kind="Shell"
      onBack={() => {}}
    />
  );
}

const output = () =>
  screen.getByLabelText(en.bgOutputLabel.replace("{{name}}", "Dev server"));

// tick lets the read due after one poll interval answer.
const tick = () =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(OUTPUT_POLL_MS);
  });

// settle lets a read under way answer.
const settle = () =>
  act(async () => {
    await vi.advanceTimersByTimeAsync(0);
  });

describe("TaskOutputView", () => {
  beforeEach(() => vi.useFakeTimers());
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  it("reads the tail, then from where it ended; split characters, colors and progress lines come out right", async () => {
    const euro = enc("€"); // 3 bytes
    const first = new Uint8Array([
      ...enc("partial line\n\x1b[32mok\x1b[0m 10%\rok 50%"),
      ...euro.slice(0, 1),
    ]);
    const second = new Uint8Array([...euro.slice(1), ...enc("\rok 100%\n")]);
    const calls = routeFetch({
      [PATH]: [
        slice(first, 4000, true),
        slice(second, 4000 + first.length),
        slice(new Uint8Array(), 4000 + first.length + second.length),
      ],
    });
    render(view());
    await settle();
    expect(calls[0].url).toBe("/api/sessions/s1/tasks/t1/output");
    // The partial first line is gone, the split character waits.
    expect(output().textContent).toBe("ok 50%");
    await tick();
    expect(calls[1].url).toBe(
      `/api/sessions/s1/tasks/t1/output?offset=${4000 + first.length}`,
    );
    expect(output().textContent).toBe("ok 100%\n");
    await tick();
    expect(calls[2].url).toContain(
      `offset=${4000 + first.length + second.length}`,
    );
  });

  it("reads a file that grew by several slices back to back", async () => {
    const calls = routeFetch({
      [PATH]: [
        page("one\n", 0, 12),
        page("two\n", 4, 12),
        page("six\n", 8, 12),
        page("", 12, 12),
      ],
    });
    render(view());
    await settle();
    expect(calls.map((c) => c.url.split("?")[1])).toEqual([
      undefined,
      "offset=4",
      "offset=8",
    ]);
    expect(output().textContent).toBe("one\ntwo\nsix\n");
    // Caught up: the next read waits for the interval.
    await act(async () => {
      await vi.advanceTimersByTimeAsync(OUTPUT_POLL_MS - 1);
    });
    expect(calls).toHaveLength(3);
    await tick();
    expect(calls).toHaveLength(4);
  });

  it("reads at most OUTPUT_PAGES slices in a row", async () => {
    let at = 0;
    const calls = routeFetch({
      [PATH]: () => {
        const answer = page("x\n", at, 1_000_000);
        at += 2;
        return answer as Response;
      },
    });
    render(view());
    await settle();
    expect(calls).toHaveLength(OUTPUT_PAGES);
    await tick();
    expect(calls).toHaveLength(2 * OUTPUT_PAGES);
  });

  it("reads an ended task's output to its end, then stops", async () => {
    const calls = routeFetch({
      [PATH]: [
        page("a\n", 0, 2),
        page("b\n", 2, 6),
        page("c\n", 4, 6),
        page("", 6, 6),
      ],
    });
    const { rerender } = render(view());
    await settle();
    rerender(view(false));
    await tick();
    expect(calls).toHaveLength(3);
    expect(output().textContent).toBe("a\nb\nc\n");
    expect(screen.getByText(en.bgEnded)).toBeInTheDocument();
    await tick();
    expect(calls).toHaveLength(3);
  });

  it("keeps the euro sign split across two reads", async () => {
    const euro = enc("€");
    routeFetch({
      [PATH]: [
        slice(new Uint8Array([...enc("cost "), ...euro.slice(0, 2)]), 0),
        slice(new Uint8Array([...euro.slice(2), ...enc("\n")]), 7),
      ],
    });
    render(view());
    await settle();
    await tick();
    expect(output().textContent).toBe("cost €\n");
  });

  it("says no output yet on not_found and keeps reading", async () => {
    const calls = routeFetch({
      [PATH]: [json(404, { code: "not_found" }), slice(enc("hello\n"), 0)],
    });
    render(view());
    await settle();
    expect(screen.getByText(en.bgNoOutput)).toBeInTheDocument();
    await tick();
    expect(calls).toHaveLength(2);
    expect(calls[1].url).not.toContain("offset");
    expect(output().textContent).toBe("hello\n");
    expect(screen.queryByText(en.bgNoOutput)).toBeNull();
  });

  it("stops on not_implemented", async () => {
    const calls = routeFetch({
      [PATH]: json(501, { code: "not_implemented" }),
    });
    render(view());
    await settle();
    expect(screen.getByText(en.bgOutputUnavailable)).toBeInTheDocument();
    await tick();
    await tick();
    expect(calls).toHaveLength(1);
  });

  it("stops on another error", async () => {
    const calls = routeFetch({ [PATH]: json(500, { code: "internal" }) });
    render(view());
    await settle();
    expect(screen.getByText(en.bgOutputFailed)).toBeInTheDocument();
    await tick();
    expect(calls).toHaveLength(1);
  });

  it("reads once more after the task ended, then stops", async () => {
    const calls = routeFetch({
      [PATH]: [slice(enc("a\n"), 0), slice(enc("b\n"), 2)],
    });
    const { rerender } = render(view());
    await settle();
    rerender(view(false));
    await tick();
    expect(calls).toHaveLength(2);
    expect(output().textContent).toBe("a\nb\n");
    expect(screen.getByText(en.bgEnded)).toBeInTheDocument();
    await tick();
    expect(calls).toHaveLength(2);
  });

  it("reads nothing more once unmounted", async () => {
    const calls = routeFetch({ [PATH]: slice(enc("a\n"), 0) });
    const { unmount } = render(view());
    await settle();
    unmount();
    await tick();
    await tick();
    expect(calls).toHaveLength(1);
  });
});
