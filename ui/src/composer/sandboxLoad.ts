import { useCallback, useState } from "react";

import { getSystemHistory } from "../api";
import type { SystemHistory } from "../api/types.gen";
import { usePoll } from "../shell/usePoll";

// Mean CPU pressure (percent) above which the sandbox counts as busy. One
// heavy check alone peaks at 20-30 %, two at once average 33-40 %
// (docs/transport.md, load admission): this is well beyond both.
const BUSY = 70;
// The minutes looked at. Over 6 the line went on and off 13 times in a day,
// over 18 3 times, and told the next half hour no worse (measured 1.1.2027).
const WINDOW = 15;
// Fewer samples than this say nothing: the sandbox was not warm throughout.
const ENOUGH = 12;
const POLL = 60_000;

// sandboxBusy: the sandbox was under high CPU pressure on average over the
// last WINDOW minutes of a history in minute buckets (range 1h). By the
// answer's own end, not this machine's clock.
export function sandboxBusy(h: SystemHistory): boolean {
  const from = Date.parse(h.to) - WINDOW * 60_000;
  const cpu = h.points
    .filter((p) => Date.parse(p.at) >= from)
    .map((p) => p.cpuAvg);
  return (
    cpu.length >= ENOUGH && cpu.reduce((a, b) => a + b, 0) / cpu.length > BUSY
  );
}

// useSandboxBusy reads the load at once and every minute while active. A
// failed read, and a form that went, forget the last answer.
export function useSandboxBusy(active: boolean): boolean {
  const [busy, setBusy] = useState(false);
  if (!active && busy) setBusy(false);
  const read = useCallback(
    (current: () => boolean) =>
      getSystemHistory("1h").then(
        (h) => {
          if (current()) setBusy(sandboxBusy(h));
        },
        () => {
          if (current()) setBusy(false);
        },
      ),
    [],
  );
  usePoll(active ? read : null, POLL);
  return busy;
}
