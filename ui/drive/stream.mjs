// How streamed answer text appears: replays a recorded turn's timing
// (record-stream.js says how to make one, and its format) in the real UI, in
// real time, with invented text.
//
//   cd ui && node drive/stream.mjs <recording.json> <out dir> [--reduced-motion]
//   cd ui && node drive/stream.mjs --sample <claude|lumpy> <out dir>
//
// Writes metrics.md, metrics.json (every frame, every delta) and stream.webm
// into the out dir. For comparing two trees on one quiet machine: React's
// development build and the video make every frame dearer than for the owner.
/* global cancelAnimationFrame, console, document, MessageChannel, performance, process, requestAnimationFrame, setTimeout, window */
import { mkdirSync, readFileSync, renameSync, writeFileSync } from "node:fs";
import { join, resolve } from "node:path";
import { parseArgs } from "node:util";

import { base } from "./data.ts";
import { start } from "./harness.mjs";

const SESSION = "w1";
const TURN = "turn-1";
// A frame this long is a visible hitch; a pause this long ends a burst; a gap
// this long is the provider's.
const LONG_FRAME = 50;
const BURST_PAUSE = 150;
const LONG_GAP = 500;
// The view rests before the replay and is watched on after it.
const LEAD = 500;
const TAIL = 1500;

// Basic plane only: a piece can be cut anywhere. Ends with a blank line, so
// that it repeats as Markdown.
const TEXT = `## How the list is read

The list comes a page at a time, and each page holds **forty** entries. A reader asks for the next one with \`?after=<id>\`, so a row added meanwhile moves nothing that is on the screen already. The old way counted rows from the start, which was simple but showed an entry twice whenever somebody added one above it.

- The first page needs no parameter and answers in a few milliseconds.
- Every further page names the last entry it has seen, not a number.
- An empty answer means the end; there is *no* separate count to keep.

\`\`\`go
func page(rows []Row, after string, size int) []Row {
	start := 0
	for i, r := range rows {
		if r.ID == after {
			start = i + 1
			break
		}
	}
	return rows[start:min(start+size, len(rows))]
}
\`\`\`

The function above reads the whole slice, which is fine for a test. In the database the same question is one index lookup, and the cost stays the same however far down the reader has scrolled.

| Case | Before | After |
| --- | --- | --- |
| First page | 12 ms | 3 ms |
| Page 200 | 340 ms | 3 ms |
| Row added above | shown twice | shown once |

What is left is the export, which still reads everything in one go. It runs at night, nobody waits for it, and \`export.go\` can follow in a change of its own once the list has proved itself.

`;

const { values, positionals } = parseArgs({
  allowPositionals: true,
  options: {
    sample: { type: "string" },
    "reduced-motion": { type: "boolean", default: false },
  },
});
const reduced = values["reduced-motion"];
const wanted = values.sample === undefined ? 2 : 1;
if (
  positionals.length !== wanted ||
  !["claude", "lumpy", undefined].includes(values.sample)
) {
  console.error(
    "usage: node drive/stream.mjs (<recording.json> | --sample <claude|lumpy>) <out dir> [--reduced-motion]",
  );
  process.exit(2);
}
const recording = values.sample
  ? sample(values.sample)
  : JSON.parse(readFileSync(positionals[0], "utf8"));
if (recording.v !== 1 || !recording.deltas?.length)
  throw new Error("not a recording of record-stream.js, or an empty one");
const out = resolve(positionals.at(-1));
mkdirSync(out, { recursive: true });

// sample invents a recording, the same one every time: only to try this tool
// without a real one. Its numbers say nothing about a provider.
function sample(kind) {
  let seed = 7;
  // mulberry32
  const random = () => {
    seed = (seed + 0x6d2b79f5) | 0;
    let t = Math.imul(seed ^ (seed >>> 15), 1 | seed);
    t = (t + Math.imul(t ^ (t >>> 7), 61 | t)) ^ t;
    return ((t ^ (t >>> 14)) >>> 0) / 2 ** 32;
  };
  const between = ([from, to]) => Math.round(from + random() * (to - from));
  const { len, gap } = {
    claude: { len: [5, 40], gap: [20, 80] },
    lumpy: { len: [200, 600], gap: [300, 900] },
  }[kind];
  const deltas = [];
  const blocks = [];
  let at = 800;
  for (const [block, size] of [1500, 6000].entries()) {
    for (let left = size; left > 0;) {
      const n = Math.min(left, between(len));
      deltas.push([at, n, block]);
      left -= n;
      at += between(gap);
    }
    blocks.push({ block, end: at });
    at += 600;
  }
  return { v: 1, provider: `sample: ${kind}`, deltas, blocks, end: at };
}

// scheduleOf is what to send when: [{ at, delta? | end?, event }], in order.
function scheduleOf({ deltas, blocks, end }, seq) {
  const event = (kind, data, more) => ({
    v: 1,
    ts: "",
    session: SESSION,
    turn: TURN,
    kind,
    data,
    ...more,
  });
  const blockId = (block) => `block-${block}`;
  // Of one ms: a block's deltas, its end, then the next block's.
  const items = [
    ...deltas.map(([at, len, block], delta) => ({ at, len, block, delta })),
    ...blocks.map(({ block, end: at }) => ({ at, block, end: true })),
  ].sort(
    (a, b) =>
      a.at - b.at ||
      a.block - b.block ||
      Number(a.end ?? false) - Number(b.end ?? false),
  );
  const texts = new Map();
  const schedule = items.map(({ at, len, block, delta }) => {
    const sent = texts.get(block) ?? "";
    if (delta === undefined)
      return {
        at,
        block,
        event: event(
          "assistant.text",
          { blockId: blockId(block), text: sent },
          { seq: ++seq, ts: new Date().toISOString() },
        ),
      };
    const from = sent.length % TEXT.length;
    const text = TEXT.repeat(Math.ceil((from + len) / TEXT.length)).slice(
      from,
      from + len,
    );
    texts.set(block, sent + text);
    return {
      at,
      block,
      delta,
      event: event("assistant.text_delta", { blockId: blockId(block), text }),
    };
  });
  schedule.push({
    at: end,
    event: event(
      "turn.ended",
      { outcome: "completed", durationMs: end },
      { seq: ++seq, ts: new Date().toISOString() },
    ),
  });
  return schedule;
}

// replay runs in the page: sends the schedule and samples every frame. Each
// timer sends the next item, so equal times keep their order and each item is a
// task of its own, as a stream's frames are.
async function replay({ session, schedule, lead, tail }) {
  const scroller = document.querySelector(".timeline");
  const content = document.querySelector(".timeline .tl");
  const frames = [];
  const sent = [];
  const painted = new MessageChannel();
  // The place is read after the paint: what follows the end moves the view up
  // to then, and reading it in the frame would force a layout of its own.
  painted.port1.onmessage = ({ data }) => {
    frames[data].fromBottom =
      scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;
  };
  let raf;
  const frame = (ts) => {
    raf = requestAnimationFrame(frame);
    // Live and finished alike: .answer stays when the block's text is whole.
    // One turn only in this log, so every answer is the running turn's.
    const shown = [...content.querySelectorAll(".answer:not(.thought)")].map(
      (el) => el.textContent.length,
    );
    frames.push({ ts, now: performance.now(), shown });
    painted.port2.postMessage(frames.length - 1);
  };
  raf = requestAnimationFrame(frame);
  const wait = (ms) => new Promise((done) => setTimeout(done, ms));
  await wait(lead);
  const t0 = performance.now();
  await new Promise((done) => {
    const next = () => {
      const item = schedule[sent.length];
      sent.push(performance.now());
      window.driveLive(session, [item.event]);
      if (sent.length === schedule.length) done();
    };
    for (const { at } of schedule)
      setTimeout(next, Math.max(0, Math.ceil(t0 + at - performance.now())));
  });
  await wait(tail);
  cancelAnimationFrame(raf);
  // The last frame's place.
  await wait(50);
  painted.port1.close();
  return {
    sent: sent.map((t) => t - t0),
    frames: frames.map(({ ts, now, shown, fromBottom }) => ({
      ts: ts - t0,
      now: now - t0,
      shown,
      fromBottom,
    })),
  };
}

// at reads a percentile (nearest rank) off numbers; null of none.
function rank(list, p) {
  if (list.length === 0) return null;
  const sorted = list.toSorted((a, b) => a - b);
  return sorted[Math.max(0, Math.ceil((p / 100) * sorted.length) - 1)];
}
const stats = (list) => ({
  count: list.length,
  median: rank(list, 50),
  p95: rank(list, 95),
  max: rank(list, 100),
});

const sum = (list) => list.reduce((a, b) => a + b, 0);

function measure({ deltas, blocks, end }, schedule, { sent, frames }) {
  const arrivals = schedule
    .map((s, i) => ({ ...s, sent: sent[i] }))
    .filter((s) => s.block !== undefined);
  const dispatched = arrivals.filter((s) => s.delta !== undefined);
  const total = frames.map((f) => sum(f.shown));
  // The frames in which the text grew.
  const updates = [];
  for (let i = 1; i < frames.length; i++)
    if (total[i] > total[i - 1])
      updates.push({ i, now: frames[i].now, grew: total[i] - total[i - 1] });

  const lags = dispatched.map((d) => {
    const u = updates.find((x) => x.now > d.sent);
    return u ? u.now - d.sent : null;
  });
  const perUpdate = updates.map(
    (u, i) =>
      dispatched.filter(
        (d) => d.sent < u.now && (i === 0 || d.sent >= updates[i - 1].now),
      ).length,
  );
  const settles = [];
  for (const [i, a] of arrivals.entries()) {
    const until = arrivals[i + 1]?.sent ?? Infinity;
    if (a.delta === undefined || until - a.sent < BURST_PAUSE) continue;
    const last = updates.findLast((u) => u.now > a.sent && u.now < until);
    if (last) settles.push(last.now - a.sent);
  }

  // A frame belongs to the block written last, and to the quarter of its final
  // length it showed by then.
  const numbers = [...new Set(deltas.map((d) => d[2]))].sort((a, b) => a - b);
  // The longest it was: a block the turn's end cut off is gone by the last frame.
  const finals = numbers.map((_, b) =>
    frames.reduce((most, f) => Math.max(most, f.shown[b] ?? 0), 0),
  );
  const rows = [];
  const grown = new Set(updates.map((u) => u.i));
  const timed = [];
  // A frame lasts until the next one's timestamp. Not from the one before: a
  // timestamp is when the frame was due, so the work that brought the text in
  // delays the next.
  for (let i = 0; i < frames.length - 1; i++) {
    if (frames[i].ts < 0) continue;
    const { now, ts, shown } = frames[i];
    const at = dispatched.findLast((d) => d.sent < now);
    const index = at && numbers.indexOf(at.block);
    const final = at && finals[index];
    timed.push({
      ms: frames[i + 1].ts - ts,
      grew: grown.has(i),
      block: at?.block,
      quarter:
        final > 0
          ? Math.min(4, Math.floor((4 * (shown[index] ?? 0)) / final) + 1)
          : undefined,
    });
  }
  const frameStats = (list) => {
    const growing = list.filter((f) => f.grew).map((f) => f.ms);
    return {
      frames: list.length,
      long: list.filter((f) => f.ms > LONG_FRAME).length,
      longest: rank(
        list.map((f) => f.ms),
        100,
      ),
      grew: growing.length,
      meanGrew: growing.length ? sum(growing) / growing.length : null,
    };
  };
  for (const block of [undefined, ...numbers])
    for (const quarter of [1, 2, 3, 4])
      rows.push({
        block: block ?? "all",
        quarter,
        ...frameStats(
          timed.filter(
            (f) =>
              f.quarter === quarter &&
              (block === undefined || f.block === block),
          ),
        ),
      });

  const gaps = deltas.slice(1).map((d, i) => d[0] - deltas[i][0]);
  // A frame whose sample the replay's end cut off has none.
  const placed = frames.filter((f) => f.ts >= 0 && f.fromBottom !== undefined);
  return {
    recording: {
      deltas: deltas.length,
      blocks: numbers.length,
      unfinished: numbers.length - blocks.length,
      chars: sum(deltas.map((d) => d[1])),
      durationMs: end,
      deltaLength: stats(deltas.map((d) => d[1])),
      gapMs: stats(gaps),
      longGaps: gaps.filter((g) => g > LONG_GAP).length,
    },
    updates: updates.length,
    charsPerUpdate: stats(updates.map((u) => u.grew)),
    deltasPerUpdate: stats(perUpdate),
    lagMs: stats(lags.filter((l) => l !== null)),
    unseen: lags.filter((l) => l === null).length,
    settleMs: stats(settles),
    frames: frameStats(timed),
    quarters: rows,
    bottom: {
      frames: placed.length,
      // The timeline's own tolerance (BOTTOM_PX).
      away: placed.filter((f) => f.fromBottom > 4).length,
      farthestPx: rank(
        placed.map((f) => f.fromBottom),
        100,
      ),
    },
    lateMs: stats(schedule.map((s, i) => sent[i] - s.at)),
  };
}

function table(head, rows) {
  const line = (cells) => `| ${cells.join(" | ")} |`;
  return [line(head), line(head.map(() => "---")), ...rows.map(line)].join(
    "\n",
  );
}

function markdown(provider, m) {
  const n = (x) => (x === null ? "-" : String(Math.round(x * 10) / 10));
  const of = (name, s) => [name, s.count, n(s.median), n(s.p95), n(s.max)];
  const r = m.recording;
  return `# Streamed text: ${provider || "no label"}${reduced ? ", reduced motion" : ""}

Recording: ${r.deltas} deltas, ${r.blocks} blocks${r.unfinished ? ` (${r.unfinished} cut off)` : ""}, ${r.chars} characters, ${n(r.durationMs / 1000)} s.

${table(
  ["metric", "count", "median", "p95", "max"],
  [
    of("delta length (chars)", r.deltaLength),
    of("provider gap (ms), not addressable by pacing", r.gapMs),
    of("characters per update", m.charsPerUpdate),
    of("deltas per update", m.deltasPerUpdate),
    of("display lag (ms)", m.lagMs),
    of("settle time (ms)", m.settleMs),
    of("replay late by (ms)", m.lateMs),
  ],
)}

${table(
  ["count", ""],
  [
    ["updates (frames in which the text grew)", m.updates],
    [
      `provider gaps > ${LONG_GAP} ms, not addressable by pacing`,
      `${r.longGaps} of ${r.gapMs.count}`,
    ],
    ["deltas with no growth after them", m.unseen],
    [
      "frames not at the bottom",
      `${m.bottom.away} of ${m.bottom.frames}, farthest ${n(m.bottom.farthestPx)} px`,
    ],
  ],
)}

Frame durations, by the quarter of the block's final length shown by then:

${table(
  [
    "block",
    "quarter",
    "frames",
    `> ${LONG_FRAME} ms`,
    "longest (ms)",
    "frames with growth",
    "their mean (ms)",
  ],
  [{ block: "whole replay", quarter: "", ...m.frames }, ...m.quarters].map(
    (q) => [
      q.block,
      q.quarter,
      q.frames,
      q.long,
      n(q.longest),
      q.grew,
      n(q.meanGrew),
    ],
  ),
)}

- Characters are rendered ones: Markdown's marks are gone.
- Display lag of a delta: from its dispatch to the first frame after it in which the shown length grew. Deltas in one frame share it. Text shown bit by bit counts from its first bit, or from an older delta's still coming: read it with the settle time.
- Settle time: from a burst's last delta (no other delta and no block end for ${BURST_PAUSE} ms) to the last frame that grew before the next one arrives. A burst whose last delta showed nothing new has none.
- Deltas per update: 0 for a frame that only showed more of what had arrived.
- Replay late by: a dispatch waited for a busy page. The display lag starts after that wait.
- A frame's duration runs from its requestAnimationFrame timestamp to the next one's. It includes React's development build and the video recording: compare runs of one machine, not with a real browser.
`;
}

const ui = await start({ shots: out });
const problems = [];
try {
  const now = new Date().toISOString();
  const event = (seq, kind, data, more) => ({
    v: 1,
    seq,
    ts: now,
    session: SESSION,
    kind,
    data,
    ...more,
  });
  const log = [
    event(1, "message.user", {
      messageId: "m1",
      text: "How does the paging work now?",
      origin: "user",
    }),
    event(2, "turn.started", { messageId: "m1" }, { turn: TURN }),
  ];
  const list = base()["/api/sessions"];
  const view = await ui.open(`/session/${SESSION}`, {
    api: {
      "/api/sessions": {
        items: list.items.map((s) =>
          s.id === SESSION ? { ...s, turnStartedAt: now } : s,
        ),
      },
    },
    events: { [SESSION]: log },
    scale: 1,
    motion: reduced ? "reduce" : "no-preference",
    video: out,
    fixed: false,
  });
  await view.page.locator(".timeline .tl:not(.tl-pending) .u-msg").waitFor();
  const schedule = scheduleOf(recording, log.length);
  const raw = await view.page.evaluate(replay, {
    session: SESSION,
    schedule,
    lead: LEAD,
    tail: TAIL,
  });
  const video = view.page.video();
  problems.push(
    ...view.log.errors,
    ...view.log.missing.map((p) => `no data for ${p}`),
  );
  await view.close();

  const metrics = measure(recording, schedule, raw);
  if (metrics.updates === 0) problems.push("no text appeared");
  const files = ["metrics.md", "metrics.json", "stream.webm"].map((f) =>
    join(out, f),
  );
  writeFileSync(files[0], markdown(recording.provider, metrics));
  writeFileSync(
    files[1],
    JSON.stringify({
      provider: recording.provider,
      reducedMotion: reduced,
      metrics,
      // ms since the replay's start, like the recording's.
      deltas: schedule.flatMap(({ at, block, delta }, i) =>
        delta === undefined
          ? []
          : [{ at, sent: raw.sent[i], len: recording.deltas[delta][1], block }],
      ),
      ends: schedule.flatMap(({ at, block, delta }, i) =>
        delta === undefined ? [{ at, sent: raw.sent[i], block }] : [],
      ),
      frames: raw.frames,
    }),
  );
  renameSync(await video.path(), files[2]);
  console.log(files.join("\n"));
} finally {
  await ui.stop();
}
if (problems.length > 0) {
  console.error(problems.join("\n"));
  process.exitCode = 1;
}
