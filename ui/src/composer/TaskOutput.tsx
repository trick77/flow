import {
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  type ReactNode,
  type Ref,
} from "react";
import { useTranslation } from "react-i18next";

import { ApiError, readTaskOutput } from "../api";
import { Icon } from "../shell/Icon";
import type { BackgroundTask } from "../timeline/fold";
import { appendOutput, splitEscape, stripAnsi } from "./ansi";

// OUTPUT_POLL_MS is the time between two reads of a task's output.
export const OUTPUT_POLL_MS = 1500;

// OUTPUT_PAGES is how many slices a writer faster than one slice per
// interval gets read back to back before the interval waits again.
const OUTPUT_PAGES = 8;

// What the output view says besides the text: reading the first slice,
// following a running task (none written yet included), the task ended (its
// last slice read), the sandbox cannot read output, a read failed.
type OutputState =
  "loading" | "live" | "ended" | "unavailable" | "failed";

// A scroller this close to its end counts as at the end.
const BOTTOM_SLACK_PX = 4;

function base64Bytes(data: string): Uint8Array {
  const bin = atob(data);
  const bytes = new Uint8Array(bin.length);
  for (let i = 0; i < bin.length; i++) bytes[i] = bin.charCodeAt(i);
  return bytes;
}

// useTaskOutput follows a background task's output: its tail first, then
// what it wrote since, every OUTPUT_POLL_MS, one read at a time. A character
// split between two reads survives (one streaming decoder), and so does an
// escape sequence. A first read that skipped the file's start drops its
// first, partial line. A file that grew by more than one slice is read
// back to back. Once running turns false one more round takes what the task
// wrote last, then it stops. Mount it per task (key): its state
// starts empty.
function useTaskOutput(
  sessionId: string,
  taskId: string,
  running: boolean,
): { text: string; state: OutputState } {
  const [text, setText] = useState("");
  const [state, setState] = useState<OutputState>("loading");
  const runs = useRef(running);
  useEffect(() => {
    runs.current = running;
  }, [running]);

  useEffect(() => {
    let cancelled = false;
    let timer: ReturnType<typeof setTimeout> | undefined;
    const decoder = new TextDecoder("utf-8");
    let offset: number | undefined;
    let carry = "";
    let kept = "";
    // The first read skipped the file's start: text until the first line
    // break is the end of a line whose start is gone.
    let partial: boolean | undefined;

    // read takes one slice and keeps its text; true while the file holds
    // more than was read. done: no read follows, the decoder lets go of a
    // character still split.
    const read = async (last: boolean): Promise<boolean> => {
      const out = await readTaskOutput(sessionId, taskId, offset);
      if (cancelled) return false;
      const bytes = base64Bytes(out.data);
      offset = out.offset + bytes.length;
      const more = bytes.length > 0 && offset < out.size;
      let s = decoder.decode(bytes, { stream: !(last && !more) });
      if (partial === undefined) partial = out.truncated;
      if (partial) {
        const nl = s.indexOf("\n");
        s = nl < 0 ? "" : s.slice(nl + 1);
        partial = nl < 0;
      }
      const [clean, rest] = splitEscape(carry + s);
      carry = rest;
      kept = appendOutput(kept, stripAnsi(clean));
      setText(kept);
      return more;
    };

    // poll reads until it has caught up with the file, at most
    // OUTPUT_PAGES slices in a row; then the interval. Once the task ended,
    // the same reads take what it wrote last, then it stops.
    const poll = async () => {
      const last = !runs.current;
      try {
        let more = true;
        for (let page = 0; more && page < OUTPUT_PAGES; page++) {
          more = await read(last);
          if (cancelled) return;
        }
        if (last) {
          setState("ended");
          return;
        }
        setState("live");
      } catch (err) {
        if (cancelled) return;
        const code = err instanceof ApiError ? err.code : undefined;
        if (code === "not_implemented") {
          setState("unavailable");
          return;
        }
        if (last) {
          setState("ended");
          return;
        }
        // A failed read is told and tried again: the next one goes on where
        // the last good one ended.
        if (code !== "not_found") setState("failed");
        // No output file yet: the task may still write one, followed as
        // live (the view says none was written).
        else if (kept === "") setState("live");
      }
      timer = setTimeout(() => void poll(), OUTPUT_POLL_MS);
    };
    void poll();
    return () => {
      cancelled = true;
      clearTimeout(timer);
    };
  }, [sessionId, taskId]);

  return { text, state };
}

// TaskOutputView is a background task's output in the popover: back to the
// list, the task's label and command, its stop, and the text it wrote so
// far. The view follows new output while scrolled to its end; scrolled up
// it stays put until scrolled back down.
export function TaskOutputView({
  sessionId,
  task,
  running,
  kind,
  stop,
  backRef,
  onBack,
}: {
  sessionId: string;
  task: BackgroundTask;
  // The task is still in the list.
  running: boolean;
  // The task's kind word ("Shell").
  kind: string;
  stop?: ReactNode;
  backRef?: Ref<HTMLButtonElement>;
  onBack: () => void;
}) {
  const { t } = useTranslation("composer");
  const { text, state } = useTaskOutput(sessionId, task.taskId, running);
  const pre = useRef<HTMLPreElement>(null);
  const follow = useRef(true);
  // A "\r" that ends the text waits for the next read; it is not shown.
  const shown = text.endsWith("\r") ? text.slice(0, -1) : text;

  useLayoutEffect(() => {
    const el = pre.current;
    if (el && follow.current) el.scrollTop = el.scrollHeight;
  }, [shown]);

  const onScroll = () => {
    const el = pre.current;
    if (!el) return;
    follow.current =
      el.scrollHeight - el.scrollTop - el.clientHeight <= BOTTOM_SLACK_PX;
  };

  const note =
    state === "loading"
      ? t("bgOutputLoading")
      : state === "unavailable"
        ? t("bgOutputUnavailable")
        : state === "failed"
          ? t("bgOutputFailed")
          : state === "ended"
            ? t("bgEnded")
            : shown === ""
              ? t("bgNoOutput")
              : undefined;

  return (
    <div className="bg-out">
      <div className="bg-out-h">
        <button
          ref={backRef}
          className="bg-back"
          type="button"
          aria-label={t("bgBack")}
          title={t("bgBack")}
          onClick={onBack}
        >
          <Icon name="back" />
        </button>
        <div className="bg-out-t">
          <div className="bg-lbl" title={task.label}>
            <span className="bg-kind">{kind}</span>
            {task.label}
          </div>
          {task.command !== undefined && (
            <div className="bg-cmd" title={task.command}>
              {task.command}
            </div>
          )}
        </div>
        {stop}
      </div>
      <pre
        ref={pre}
        className="bg-out-text"
        tabIndex={0}
        aria-label={t("bgOutputLabel", { name: task.label })}
        onScroll={onScroll}
      >
        {shown}
      </pre>
      {note !== undefined && (
        <p
          className={
            state === "failed" || state === "unavailable"
              ? "bg-out-note bad"
              : "bg-out-note"
          }
          role="status"
        >
          {note}
        </p>
      )}
    </div>
  );
}
