// What a plan's version changed against the one before, by the lines of its
// source: which lines are new or worded anew, and the Markdown plugin that
// marks the passages they stand in.

// What it reads and writes of a parsed node (mdast).
interface ChangeNode {
  type: string;
  checked?: boolean | null;
  children?: ChangeNode[];
  position?: { start: { line: number }; end: { line: number } };
  data?: {
    hName?: string;
    hProperties?: Record<string, unknown>;
  };
}

export interface PlanChanges {
  // The new text's lines (from 1) the old one does not have.
  lines: ReadonlySet<number>;
  // The old text has lines the new one no longer has, reworded ones too.
  removed: boolean;
}

// Beyond this many line pairs nothing is compared: no plan comes near.
const MAX_PAIRS = 4_000_000;

// A line as it reads: neither its indent nor a renumbered list item's number
// is a change.
const reads = (line: string) =>
  line
    .trim()
    .replace(/^\d+[.)]\s+/, "")
    .replace(/\s+/g, " ");

interface Line {
  n: number;
  text: string;
}

const linesOf = (text: string): Line[] =>
  text
    .split("\n")
    .map((l, i) => ({ n: i + 1, text: reads(l) }))
    .filter((l) => l.text !== "");

// planChanges compares two versions by their longest common run of lines.
export function planChanges(before: string, after: string): PlanChanges {
  let a = linesOf(before);
  let b = linesOf(after);
  let head = 0;
  while (head < a.length && head < b.length && a[head].text === b[head].text)
    head++;
  let tail = 0;
  while (
    tail < a.length - head &&
    tail < b.length - head &&
    a[a.length - 1 - tail].text === b[b.length - 1 - tail].text
  )
    tail++;
  a = a.slice(head, a.length - tail);
  b = b.slice(head, b.length - tail);
  if (a.length * b.length > MAX_PAIRS)
    return { lines: new Set(b.map((l) => l.n)), removed: a.length > 0 };
  // len[i][j]: the common lines of a from i on and b from j on.
  const width = b.length + 1;
  const len = new Uint32Array((a.length + 1) * width);
  for (let i = a.length - 1; i >= 0; i--)
    for (let j = b.length - 1; j >= 0; j--)
      len[i * width + j] =
        a[i].text === b[j].text
          ? len[(i + 1) * width + j + 1] + 1
          : Math.max(len[(i + 1) * width + j], len[i * width + j + 1]);
  const lines = new Set<number>();
  let removed = false;
  let i = 0;
  let j = 0;
  while (i < a.length || j < b.length) {
    if (i < a.length && j < b.length && a[i].text === b[j].text) {
      i++;
      j++;
    } else if (
      j < b.length &&
      (i === a.length || len[i * width + j + 1] >= len[(i + 1) * width + j])
    ) {
      lines.add(b[j++].n);
    } else {
      removed = true;
      i++;
    }
  }
  return { lines, removed };
}

const CHANGED = "chg";

// touched is whether a changed line stands in the node, the lists nested in
// an item left to their own items.
function touched(n: ChangeNode, lines: ReadonlySet<number>): boolean {
  if (!n.position) return false;
  const inner = (n.type === "listItem" ? (n.children ?? []) : []).filter(
    (c) => c.type === "list" && c.position,
  );
  for (let l = n.position.start.line; l <= n.position.end.line; l++) {
    if (!lines.has(l)) continue;
    const own = inner.every(
      (c) => l < c.position!.start.line || l > c.position!.end.line,
    );
    if (own) return true;
  }
  return false;
}

function markItems(list: ChangeNode, lines: ReadonlySet<number>): void {
  for (const item of list.children ?? []) {
    if (touched(item, lines)) {
      const given = item.data?.hProperties?.className;
      const classes = Array.isArray(given)
        ? given
        : typeof item.checked === "boolean"
          ? ["task-list-item"]
          : [];
      item.data = {
        ...item.data,
        hProperties: {
          ...item.data?.hProperties,
          className: [...classes, CHANGED],
        },
      };
    }
    for (const c of item.children ?? [])
      if (c.type === "list") markItems(c, lines);
  }
}

// markChanges marks a document's changed passages: a list by its items, any
// other block as a whole, neighbours under one mark.
export function markChanges(
  tree: ChangeNode,
  lines: ReadonlySet<number>,
): void {
  const out: ChangeNode[] = [];
  let run: ChangeNode | undefined;
  for (const n of tree.children ?? []) {
    if (n.type !== "list" && touched(n, lines)) {
      if (!run) {
        run = {
          // Unknown to mdast: rendered as the element its data names.
          type: "changedPassage",
          data: { hName: "div", hProperties: { className: [CHANGED] } },
          children: [],
        };
        out.push(run);
      }
      run.children?.push(n);
      continue;
    }
    run = undefined;
    if (n.type === "list") markItems(n, lines);
    out.push(n);
  }
  tree.children = out;
}
