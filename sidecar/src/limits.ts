// Size limits of the contract (docs/architecture.md, "Crash safety"; the
// capped fields in contract/events.schema.json). Every size is in UTF-8
// bytes, never in UTF-16 code units.

import type { EventDraft } from "./contract/events.gen.js";

// CAP is the bound for tool output, raw tool inputs, raw results and raw
// pass-through payloads: 16 KiB.
export const CAP = 16 << 10;

// MAX_LINE is the host's event.MaxLine. The host drops a longer line.
export const MAX_LINE = 1 << 20;

// LINE_BUDGET is what one draft line may take: the host wraps it in an
// envelope (v, seq, ts, session, turn) and re-encodes the payload with Go's
// HTML escaping, which goSize accounts for.
export const LINE_BUDGET = MAX_LINE - (16 << 10);

const encoder = new TextEncoder();
// ignoreBOM keeps a U+FEFF a cut piece starts with: it is part of the text.
const decoder = new TextDecoder("utf-8", { ignoreBOM: true });

export function byteLength(s: string): number {
  return encoder.encode(s).length;
}

// goSize is the length of a JSON text once Go's encoding/json re-encodes it
// (the host stores drafts as json.RawMessage, which Marshal compacts with HTML
// escaping): <, > and & become six-byte \u escapes, U+2028 and U+2029 too.
export function goSize(json: string): number {
  let n = byteLength(json);
  for (const ch of json) {
    if (ch === "<" || ch === ">" || ch === "&") n += 5;
    else if (ch === " " || ch === " ") n += 3;
  }
  return n;
}

// headBytes is the longest prefix of s within max bytes, cut on a code point.
export function headBytes(s: string, max: number): string {
  const b = encoder.encode(s);
  if (b.length <= max) return s;
  let end = Math.max(0, max);
  // Back off continuation bytes (10xxxxxx) to the start of a code point.
  while (end > 0 && (b[end] & 0xc0) === 0x80) end--;
  return decoder.decode(b.subarray(0, end));
}

// tailBytes is the longest suffix of s within max bytes, cut on a code point.
export function tailBytes(s: string, max: number): string {
  const b = encoder.encode(s);
  if (b.length <= max) return s;
  let start = b.length - Math.max(0, max);
  while (start < b.length && (b[start] & 0xc0) === 0x80) start++;
  return decoder.decode(b.subarray(start));
}

const ELLIPSIS = "\n…\n";

// cutHeadTail keeps the head and the tail of a text longer than max bytes, the
// rule for tool output: "head and tail when longer".
export function cutHeadTail(
  s: string,
  max = CAP,
): { text: string; truncated: boolean } {
  if (byteLength(s) <= max) return { text: s, truncated: false };
  const room = max - byteLength(ELLIPSIS);
  const head = headBytes(s, Math.floor(room / 2));
  const tail = tailBytes(s, room - byteLength(head));
  return { text: head + ELLIPSIS + tail, truncated: true };
}

// THINKING_CAP is the bound for one thinking block, the host's
// adapterkit.ThinkingCap: 2 KiB.
export const THINKING_CAP = 2 << 10;

// THINKING_MARK stands between head and tail of a cut thinking block, as a
// paragraph of its own: the text is rendered as Markdown, which would join
// ELLIPSIS's single newlines into the neighbouring lines.
const THINKING_MARK = "\n\n…\n\n";

// cutThinking is the rule for a thinking block, the same as the host's
// adapterkit.CutThinking: head and tail when longer than THINKING_CAP, cut on
// line boundaries where one is in reach, else on a code point. The text is
// rendered as Markdown, so a code fence the head leaves open is closed and one
// the tail starts in is opened again, within the cap; a fence that would hold
// nothing at the cut is left out.
export function cutThinking(s: string): { text: string; truncated: boolean } {
  if (byteLength(s) <= THINKING_CAP) return { text: s, truncated: false };
  const room = THINKING_CAP - byteLength(THINKING_MARK);
  const head = thinkingHead(s, Math.floor(room / 2));
  const tail = thinkingTail(s, room - byteLength(head));
  return { text: head + THINKING_MARK + tail, truncated: true };
}

// thinkingHead is the head of a cut thinking block within max bytes, its
// fences balanced.
function thinkingHead(s: string, max: number): string {
  // What closing the fence costs; a shorter head may end in another fence, or
  // in none.
  let cost = 0;
  for (;;) {
    let head = headLines(s, max - cost);
    if (s[head.length] !== "\n") {
      // The cut went through a line. Its kept part must not open or close a
      // fence: what the line is in s no longer shows, so a part that would be
      // read as a fence line goes.
      const last = head.lastIndexOf("\n") + 1;
      const before = openFence(head, last).marker;
      if (nextFence(before, head.slice(last)) !== before)
        head = head.slice(0, Math.max(last - 1, 0));
    }
    const { marker, at } = openFence(head, head.length);
    if (marker === "") return head;
    const opener = head.indexOf("\n", at);
    if (opener < 0 || isBlank(head.slice(opener)))
      return head.slice(0, Math.max(at - 1, 0));
    const need = marker.length + 1;
    if (byteLength(head) + need <= max) return `${head}\n${marker}`;
    // A marker that long is not worth the text it displaces.
    if (need > Math.floor(max / 2)) return head;
    cost = need;
  }
}

// thinkingTail is the tail of a cut thinking block within max bytes, its
// fences balanced.
function thinkingTail(s: string, max: number): string {
  // What opening the fence again costs; a shorter tail may start in another
  // fence, or in none.
  let cost = 0;
  for (;;) {
    let tail = tailLines(s, max - cost);
    const start = s.length - tail.length;
    const { marker } = openFence(s, start);
    let partial = s[start - 1] !== "\n";
    if (partial) {
      // The cut went through a line. The lines after it are read in the state
      // the whole line leaves, so the kept part goes when the line is a fence
      // line in s or the part alone would be read as one.
      const before = openFence(s, s.lastIndexOf("\n", start - 1) + 1).marker;
      const part = tail.split("\n", 1)[0];
      const rest = tail.slice(part.length + 1);
      if (
        rest !== "" &&
        (before !== marker || nextFence(marker, part) !== marker)
      ) {
        tail = rest;
        partial = false;
      }
    }
    if (marker === "") return tail;
    if (!partial) {
      const rest = afterCloser(tail, marker);
      if (rest !== undefined) return rest;
    }
    const need = marker.length + 1;
    if (byteLength(tail) + need <= max) return `${marker}\n${tail}`;
    // A marker that long is not worth the text it displaces.
    if (need > Math.floor(max / 2)) return tail;
    cost = need;
  }
}

const NEWLINE = 0x0a;

// headLines is the longest prefix of s within max bytes that ends at a line
// end, its newline left out, or what headBytes keeps when the line end would
// leave less than half of max. s is longer than max.
function headLines(s: string, max: number): string {
  const b = encoder.encode(s);
  const i = b.lastIndexOf(NEWLINE, max);
  return i > 0 && 2 * i >= max
    ? decoder.decode(b.subarray(0, i))
    : headBytes(s, max);
}

// tailLines is the longest suffix of s within max bytes that starts at a line
// start, or what tailBytes keeps when the line start would leave less than
// half of max. s is longer than max.
function tailLines(s: string, max: number): string {
  const b = encoder.encode(s);
  // The newline before the suffix is not part of it.
  const i = b.indexOf(NEWLINE, b.length - max - 1);
  const kept = b.length - i - 1;
  return i >= 0 && kept > 0 && 2 * kept >= max
    ? decoder.decode(b.subarray(i + 1))
    : tailBytes(s, max);
}

// openFence is the marker of the code fence open at index n of s and where its
// line starts, "" when none is. The rule is the UI renderer's
// (ui/src/timeline/Markdown.tsx, FENCE and closing): at most three white-space
// characters stand before an opener, any number before a closer, which is the
// same character, at least as long, with nothing after it.
function openFence(s: string, n: number): { marker: string; at: number } {
  let marker = "";
  let at = 0;
  let i = 0;
  for (const line of s.split("\n")) {
    if (i >= n) break;
    if (marker === "") at = i;
    marker = nextFence(marker, line);
    i += line.length + 1;
  }
  return { marker, at };
}

// nextFence is the marker of the fence open after line, marker the one open
// before it, "" when none is.
function nextFence(marker: string, line: string): string {
  if (marker === "") {
    const { indent, run } = fenceRun(line);
    return indent <= 3 ? run : "";
  }
  return closesFence(line, marker) ? "" : marker;
}

// fenceRun is the run of three or more backticks or tildes a line starts with,
// the number of white-space characters before it, and what follows it; run is
// "" when the line is no fence.
function fenceRun(line: string): { indent: number; run: string; rest: string } {
  const m = /^(\s*)(`{3,}|~{3,})/.exec(line);
  return m === null
    ? { indent: 0, run: "", rest: "" }
    : { indent: m[1].length, run: m[2], rest: line.slice(m[0].length) };
}

// closesFence says whether line closes the fence marker opened.
function closesFence(line: string, marker: string): boolean {
  const { run, rest } = fenceRun(line);
  return run.startsWith(marker) && isBlank(rest);
}

// afterCloser is what follows the line that closes marker's fence when only
// blank lines stand before it in s, else undefined.
function afterCloser(s: string, marker: string): string | undefined {
  let at = 0;
  for (const line of s.split("\n")) {
    at += line.length + 1;
    if (closesFence(line, marker)) return s.slice(at);
    if (!isBlank(line)) break;
  }
  return undefined;
}

function isBlank(s: string): boolean {
  return /^\s*$/.test(s);
}

// capJSON is the rule for raw values (tool input, raw result, pass-through
// raw): as they are within CAP bytes of encoded JSON, else the first CAP bytes
// of that JSON as a string, truncated set.
export function capJSON(
  value: unknown,
  max = CAP,
): { value: unknown; truncated: boolean } {
  let json: string;
  try {
    json = JSON.stringify(value) ?? "null";
  } catch {
    return { value: "[not serializable]", truncated: true };
  }
  if (byteLength(json) <= max) return { value, truncated: false };
  return { value: headBytes(json, max), truncated: true };
}

// shortenStrings cuts every string inside value to head and tail of max
// bytes: the last resort for a draft that is still over the line budget.
function shortenStrings(value: unknown, max: number): unknown {
  if (typeof value === "string") return cutHeadTail(value, max).text;
  if (Array.isArray(value)) return value.map((v) => shortenStrings(v, max));
  if (value !== null && typeof value === "object") {
    const out: Record<string, unknown> = {};
    for (const [k, v] of Object.entries(value)) out[k] = shortenStrings(v, max);
    return out;
  }
  return value;
}

// headString is the longest prefix of s whose JSON string encoding stays
// within room bytes as Go writes it.
function headString(s: string, room: number): string {
  let max = room;
  for (;;) {
    const head = headBytes(s, max);
    const size = goSize(JSON.stringify(head));
    if (size <= room || head === "") return head;
    // Escaping makes the encoding longer than the text: shrink in proportion.
    max = Math.min(max - 1, Math.floor((max * room) / size));
  }
}

// Drafts the owner must answer: one the host never sees would leave the SDK
// waiting forever, so it is never swapped for a notice (the caller denies
// the request instead).
const REQUEST_KINDS: ReadonlySet<string> = new Set([
  "permission.requested",
  "question.asked",
  "plan.proposed",
]);

// The summary fields of a tool row, shortened before its input.
const SUMMARY_FIELDS = ["path", "command", "pattern", "url", "description"];

function fits(line: string): boolean {
  return goSize(line) <= LINE_BUDGET;
}

// fitDraft returns the draft's stdout line, shortened until the host can
// take it. A tool.started first has its summary fields cut, then its input
// becomes the first part of its JSON, as a string, with inputTruncated set
// (the contract's rule; set whenever the input changes). In any draft long
// strings (assistant text, a plan, a question) are then cut to head and
// tail. A draft still over the budget is replaced by a notice that keeps its
// command id, except a request: then fitDraft returns undefined.
export function fitDraft(d: EventDraft): string | undefined {
  let line = JSON.stringify(d);
  if (fits(line)) return line;
  let data = d.data as Record<string, unknown> | null;
  const tool =
    d.kind === "tool.started" && data !== null && typeof data === "object";
  if (tool && data !== null) {
    data = { ...data };
    for (const k of SUMMARY_FIELDS) {
      const v = data[k];
      if (typeof v === "string") data[k] = cutHeadTail(v).text;
    }
    line = JSON.stringify({ ...d, data });
    if (fits(line)) return line;
    if (data.input !== undefined) {
      const rest = { ...data, input: "", inputTruncated: true };
      const room = LINE_BUDGET - goSize(JSON.stringify({ ...d, data: rest }));
      data = {
        ...rest,
        input: headString(JSON.stringify(data.input) ?? "", Math.max(room, 0)),
      };
      line = JSON.stringify({ ...d, data });
      if (fits(line)) return line;
    }
  }
  for (const max of [LINE_BUDGET / 8, CAP * 4, CAP]) {
    const short = shortenStrings(data, max) as Record<string, unknown> | null;
    if (tool && short !== null && short.input !== undefined)
      short.inputTruncated = true;
    line = JSON.stringify({ ...d, data: short });
    if (fits(line)) return line;
  }
  if (REQUEST_KINDS.has(d.kind)) return undefined;
  const notice: EventDraft = {
    kind: "notice",
    data: {
      code: "draft_too_large",
      level: "warning",
      params: { kind: String(d.kind) },
    },
  };
  if (d.parentTool !== undefined) notice.parentTool = d.parentTool;
  if (d.cmd !== undefined) notice.cmd = d.cmd;
  return JSON.stringify(notice);
}
