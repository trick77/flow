// Terminal output as plain text: a background task's output file holds what
// the command wrote, colors and progress lines included.

// One escape sequence: OSC (ESC ] … BEL or ESC \), CSI (ESC [ params
// final) or a short ESC sequence (ESC ( B, ESC 7, ESC =; its final byte is
// never "[" or "]", which open the longer two).
const SEQUENCE =
  "\\x1b\\][^\\x07\\x1b]*(?:\\x07|\\x1b\\\\)" +
  "|\\x1b\\[[0-?]*[ -/]*[@-~]" +
  "|\\x1b[ -/]*[0-Z\\\\^-~]";

// A complete sequence at the start of a string.
const COMPLETE = new RegExp(`^(?:${SEQUENCE})`);

// Every sequence, and the control characters a <pre> cannot show (all but
// tab, newline and carriage return).
const ESCAPES = new RegExp(
  `${SEQUENCE}|[\\x00-\\x08\\x0b\\x0c\\x0e-\\x1f\\x7f]`,
  "g",
);

// An unfinished sequence longer than this is no sequence: it is dropped.
const MAX_CARRY = 512;

// MAX_KEPT is how much output a view keeps, in characters (~256 KiB).
export const MAX_KEPT = 256 * 1024;

// stripAnsi drops escape sequences (colors, cursor moves, titles) and the
// control characters other than tab, newline and carriage return.
export function stripAnsi(s: string): string {
  return s.replace(ESCAPES, "");
}

// splitEscape splits off an escape sequence the chunk ends in the middle of:
// it goes in front of the next chunk.
export function splitEscape(s: string): [text: string, carry: string] {
  // An OSC still open (a title, a link) is carried from its "ESC ]": a
  // bare ESC at the end may be the start of its "ESC \" terminator, and
  // without its opener the title would show as text.
  const osc = s.lastIndexOf("\x1b]");
  if (osc >= 0) {
    const open = s.slice(osc);
    if (!COMPLETE.test(open) && open.length <= MAX_CARRY) {
      return [s.slice(0, osc), open];
    }
  }
  const i = s.lastIndexOf("\x1b");
  if (i < 0) return [s, ""];
  const rest = s.slice(i);
  if (COMPLETE.test(rest) || rest.length > MAX_CARRY) return [s, ""];
  return [s.slice(0, i), rest];
}

// applyCR applies carriage returns as a terminal would: a "\r" not followed
// by "\n" goes back to the start of the line, so only the text after a
// line's last "\r" stays. "\r\n" is a line break. A "\r" that ends the text
// stays as it is: the next chunk decides whether it breaks the line.
export function applyCR(s: string): string {
  if (!s.includes("\r")) return s;
  const lines = s.split("\n");
  const last = lines.length - 1;
  return lines
    .map((line, i) => {
      if (i < last) {
        const body = line.endsWith("\r") ? line.slice(0, -1) : line;
        return body.slice(body.lastIndexOf("\r") + 1);
      }
      const pending = line.endsWith("\r");
      const body = pending ? line.slice(0, -1) : line;
      return body.slice(body.lastIndexOf("\r") + 1) + (pending ? "\r" : "");
    })
    .join("\n");
}

// appendOutput adds a chunk (escape sequences already stripped) to the text
// kept so far: the kept text's open last line takes the chunk's carriage
// returns too. Past max the oldest lines go.
export function appendOutput(
  kept: string,
  chunk: string,
  max = MAX_KEPT,
): string {
  const cut = kept.lastIndexOf("\n") + 1;
  let out = kept.slice(0, cut) + applyCR(kept.slice(cut) + chunk);
  if (out.length > max) {
    const from = out.indexOf("\n", out.length - max);
    out = from < 0 ? out.slice(out.length - max) : out.slice(from + 1);
  }
  return out;
}
