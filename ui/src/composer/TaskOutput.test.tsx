import { act, render, screen } from "@testing-library/react";

import { resources } from "../i18n/resources";
import { json, routeFetch, type Answer } from "../test/routeFetch";
import type { BackgroundTask } from "../timeline/fold";
import { OUTPUT_POLL_MS, TaskOutputView } from "./TaskOutput";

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

  it("goes on reading after a failed read, from where it was", async () => {
    const calls = routeFetch({
      [PATH]: [
        page("a\n", 0, 2),
        json(503, { code: "sandbox_unavailable" }),
        page("b\n", 2, 4),
      ],
    });
    render(view());
    await settle();
    await tick();
    expect(output().textContent).toBe("a\n");
    await tick();
    expect(calls[2].url).toContain("offset=2");
    expect(output().textContent).toBe("a\nb\n");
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
});
