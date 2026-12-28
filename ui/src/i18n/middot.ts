// SEP is the middot between two parts of a line, an en space each side: plain
// spaces read cramped (owner decision). A literal en space trips the linter.
const EN = String.fromCharCode(0x2002);
export const SEP = `${EN}·${EN}`;

// spaced gives every middot in an area's texts its en spaces, so a text is
// written with plain ones. The sidebar's stay plain: its rows are narrow
// (owner decision).
export function spaced<T>(texts: T): T {
  if (typeof texts === "string")
    return texts
      .replace(/ · /g, SEP)
      .replace(/^· /, `·${EN}`)
      .replace(/ ·$/, `${EN}·`) as T;
  if (typeof texts === "object" && texts !== null)
    return Object.fromEntries(
      Object.entries(texts).map(([k, v]) => [k, spaced<unknown>(v)]),
    ) as T;
  return texts;
}
