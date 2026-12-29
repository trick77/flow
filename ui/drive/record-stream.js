// Records when a real turn's answer text arrives, for stream.mjs to replay:
// times and lengths only, no text, no ids.
//
// Open the session in Flow, paste this whole file into the browser's console,
// wait for "ready", THEN send the message. When the turn ends, the recording
// is in the clipboard and in the console: save it as a .json file. Keep the tab
// in front meanwhile.
//
//   { "v": 1,
//     "provider": "claude",             the label typed at the start, or ""
//     "deltas": [[at, len, block], …],  at: ms since turn.started; len: UTF-16
//                                       units; block: 0, 1, 2… as they start
//     "blocks": [{ "block": 0, "end": at }, …],
//                                       the finished text arrived; none for a
//                                       block the turn's end cut off
//     "end": at }                       turn.ended
//
// Not recorded: a subagent's text, tool calls, a block that came without
// deltas. A turn without any delta is skipped, the next one is recorded.
/* global console, copy, EventSource, location, navigator, performance, prompt */
(() => {
  const warn = (what) => console.warn(`record-stream: ${what}`);
  // The console's own copy() works without the page's focus, the clipboard API
  // does not. Taken now: it is gone once the snippet has run.
  const toClipboard =
    typeof copy === "function"
      ? // oxlint-disable-next-line no-undef
        copy
      : (text) => navigator.clipboard.writeText(text);

  const named = /^\/session\/([^/]+)\/?$/.exec(location.pathname)?.[1];
  const id = named
    ? decodeURIComponent(named)
    : prompt("Session id (the address names none)")?.trim();
  if (!id) {
    warn("no session, nothing recorded");
    return;
  }
  const provider = prompt("Provider or model, as a label (may be empty)") ?? "";

  let caughtUp = false;
  let warned = false;
  // The turn being recorded.
  let turn;

  const finish = (end) => {
    es.close();
    const { deltas, blocks } = turn;
    const json = JSON.stringify({ v: 1, provider, deltas, blocks, end });
    console.log(json);
    const failed = () => warn("not in the clipboard, take it from above");
    try {
      Promise.resolve(toClipboard(json)).then(
        () => console.log("record-stream: done, copied"),
        failed,
      );
    } catch {
      failed();
    }
  };

  const onDelta = ({ blockId, text }, now) => {
    if (!turn) {
      if (!warned) warn("started mid-answer, recording the next turn");
      warned = true;
      return;
    }
    // The log and the live text are two sources: a delta can come after its
    // block's finished text.
    if (turn.dropped.has(blockId) || turn.ended.has(blockId)) return;
    if (!turn.ids.has(blockId)) turn.ids.set(blockId, turn.ids.size);
    turn.deltas.push([
      Math.round(now - turn.start),
      text.length,
      turn.ids.get(blockId),
    ]);
  };

  // No ?after: the log is read from its start, as the app does.
  const es = new EventSource(`/api/sessions/${encodeURIComponent(id)}/events`);
  es.addEventListener("flow", (ev) => {
    const now = performance.now();
    const { kind, data, parentTool } = JSON.parse(ev.data);
    if (kind === "stream.caught_up") {
      if (!caughtUp) console.log("record-stream: ready, send the message");
      caughtUp = true;
      return;
    }
    if (!caughtUp || parentTool !== undefined) return;
    switch (kind) {
      case "turn.started":
        turn = {
          start: now,
          ids: new Map(),
          dropped: new Set(),
          ended: new Set(),
          deltas: [],
          blocks: [],
        };
        break;
      case "live.snapshot":
        // Deltas between the two subscriptions are lost.
        if (data.blocks.some(({ blockId }) => turn?.ids.has(blockId))) {
          warn(
            "the live stream was renewed mid-answer, recording the next turn",
          );
          turn = undefined;
          warned = true;
          break;
        }
        for (const { blockId } of data.blocks) {
          warn("a block began before the recording, dropped");
          turn?.dropped.add(blockId);
        }
        break;
      case "assistant.text_delta":
        onDelta(data, now);
        break;
      case "assistant.text":
        if (turn?.ids.has(data.blockId) && !turn.ended.has(data.blockId)) {
          turn.ended.add(data.blockId);
          turn.blocks.push({
            block: turn.ids.get(data.blockId),
            end: Math.round(now - turn.start),
          });
        }
        break;
      case "turn.ended":
        if (turn?.deltas.length > 0) finish(Math.round(now - turn.start));
        else {
          if (turn) warn("a turn without streamed text, recording the next");
          turn = undefined;
          warned = false;
        }
        break;
    }
  });
  // What came during a gap is lost or comes all at once: no timing left.
  es.addEventListener("error", () => {
    if (turn) warn("connection lost, recording the next turn");
    turn = undefined;
    caughtUp = false;
    warned = false;
    if (es.readyState === 2) warn("the stream is closed, start again");
  });
})();
