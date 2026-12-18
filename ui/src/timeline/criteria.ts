// markCriteria shows a plan's acceptance criteria as rows: in the first
// section headed "Acceptance criteria" (any level, up to the next heading of
// the same or a higher level) that holds any, every item of a list directly
// in it whose text starts with AC-<n>. Close to adapterkit.AcceptanceCriteria,
// which reads them for the acceptance check, but only list items: a line
// without a list mark, or an AC-n anywhere else, renders as written.

// What it reads and writes of a parsed node (mdast).
export interface CriteriaNode {
  type: string;
  value?: string;
  depth?: number;
  checked?: boolean | null;
  children?: CriteriaNode[];
  data?: {
    hName?: string;
    hProperties?: Record<string, unknown>;
  };
}

// The guard the rewrite before it already holds: deeper than any text meant
// to be read.
const MAX_DEPTH = 100;

const HEAD = /\bacceptance criteria\b/i;
// An id alone, as a strong, emphasis or code span holds it.
const ID_ALONE = /^AC-(\d+)\s*[:.)\-–—]*\s*$/;
// An id at a text's start, with what may separate it from the criterion.
const ID_START = /^AC-(\d+)(?![\w-])\s*[:.)\-–—]*\s*/;
const SEP = /^\s*[:.)\-–—]*\s*/;
const CHECK = "(check:";
// What may stand after a check's closing bracket.
const TAIL = /^([.;!]?)\s*$/;

const text = (value: string): CriteriaNode => ({ type: "text", value });

function el(
  hName: string,
  className: string,
  children: CriteriaNode[],
): CriteriaNode {
  return {
    // Unknown to mdast: rendered as the element its data names.
    type: "acceptanceCriterion",
    data: { hName, hProperties: { className: [className] } },
    children,
  };
}

function plain(n: CriteriaNode, depth: number): string {
  if (depth > MAX_DEPTH) throw new Error("Markdown nested too deeply");
  return n.value ?? n.children?.map((c) => plain(c, depth + 1)).join("") ?? "";
}

// takeId takes the id off the start of a paragraph's inline nodes: plain,
// or a strong, an emphasis or a code span that holds it alone.
function takeId(kids: CriteriaNode[]): string | undefined {
  const first = kids[0];
  if (first === undefined) return undefined;
  if (first.type === "text") {
    const m = ID_START.exec(first.value ?? "");
    if (m === null) return undefined;
    first.value = (first.value ?? "").slice(m[0].length);
    if (first.value === "") kids.shift();
    return `AC-${m[1]}`;
  }
  const alone =
    first.type === "inlineCode"
      ? first.value
      : (first.type === "strong" || first.type === "emphasis") &&
          first.children?.length === 1 &&
          first.children[0].type === "text"
        ? first.children[0].value
        : undefined;
  const m = alone === undefined ? null : ID_ALONE.exec(alone);
  if (m === null) return undefined;
  kids.shift();
  const next = kids[0];
  if (next?.type === "text") {
    next.value = (next.value ?? "").replace(SEP, "");
    if (next.value === "") kids.shift();
  }
  return `AC-${m[1]}`;
}

// depthAfter is the bracket depth after a node's text, code spans not
// counted; -1 when the check's bracket closes inside it (only a top-level
// text may close it).
function depthAfter(n: CriteriaNode, open: number, depth: number): number {
  if (depth > MAX_DEPTH) throw new Error("Markdown nested too deeply");
  if (n.type === "inlineCode") return open;
  if (n.type === "text") {
    for (const ch of n.value ?? "") {
      if (ch === "(") open++;
      else if (ch === ")" && --open === 0) return -1;
    }
    return open;
  }
  for (const c of n.children ?? []) {
    open = depthAfter(c, open, depth + 1);
    if (open < 0) return -1;
  }
  return open;
}

// splitCheck takes a trailing "(check: …)" off a paragraph's inline nodes:
// the last one in its text (not in a code span), its brackets balanced, the
// paragraph ending with its ")" and at most one of . ; !, which stays with
// the criterion. Anything else leaves the paragraph as it is.
function splitCheck(kids: CriteriaNode[]): CriteriaNode[] | undefined {
  let at = -1;
  let from = -1;
  for (let i = kids.length - 1; i >= 0 && at < 0; i--) {
    if (kids[i].type !== "text") continue;
    const idx = (kids[i].value ?? "").toLowerCase().lastIndexOf(CHECK);
    if (idx >= 0) [at, from] = [i, idx];
  }
  if (at < 0) return undefined;
  const head = kids[at].value ?? "";
  const first = text(head.slice(from + CHECK.length));
  const rest = [first, ...kids.slice(at + 1)];
  let open = 1;
  for (let i = 0; i < rest.length; i++) {
    const n = rest[i];
    if (n.type !== "text") {
      open = depthAfter(n, open, 0);
      if (open < 0) return undefined;
      continue;
    }
    const value = n.value ?? "";
    for (let j = 0; j < value.length; j++) {
      const ch = value[j];
      if (ch === "(") open++;
      if (ch !== ")") continue;
      if (open > 1) {
        open--;
        continue;
      }
      // The check's own bracket: the paragraph ends here.
      const tail = TAIL.exec(value.slice(j + 1));
      if (tail === null || i !== rest.length - 1) return undefined;
      const check = [...rest.slice(0, i), text(value.slice(0, j))];
      check[0] = text((check[0].value ?? "").trimStart());
      const last = check[check.length - 1];
      if (last.type === "text") last.value = (last.value ?? "").trimEnd();
      const shown = check.filter((c) => c.type !== "text" || c.value !== "");
      if (shown.length === 0) return undefined;
      const before = head.slice(0, from).trimEnd();
      kids.splice(at);
      if (before !== "") kids.push(text(before));
      if (tail[1] !== "") {
        const end = kids[kids.length - 1];
        if (end?.type === "text") end.value = (end.value ?? "") + tail[1];
        else kids.push(text(tail[1]));
      }
      return shown;
    }
  }
  return undefined;
}

// As adapterkit reads them: the first 20, the first of a repeated number.
const MAX_CRITERIA = 20;

// A line adapterkit takes for a criterion: an id after nothing but list
// marks, quote marks and emphasis.
const ID_LINE = /^[\s>*_+\-[\]x.\d)`]*\bAC-\d+\b/m;

// mentions is whether a block holds a line adapterkit reads as a criterion,
// shown as a row or not: the section that holds one is the one it reads.
function mentions(n: CriteriaNode, depth: number): boolean {
  if (depth > MAX_DEPTH) throw new Error("Markdown nested too deeply");
  if (n.type === "code") return false;
  if (n.type === "paragraph") return ID_LINE.test(plain(n, depth));
  return n.children?.some((c) => mentions(c, depth + 1)) ?? false;
}

// criterion turns a list item into a criterion's row, when its text starts
// with an id not seen before: the id, the text, its check on a line of its
// own. A task list item keeps its checkbox and stays as written.
function criterion(
  item: CriteriaNode,
  label: string,
  seen: Set<string>,
): boolean {
  if (item.type !== "listItem" || typeof item.checked === "boolean") {
    return false;
  }
  const kids = item.children ?? [];
  const para = kids[0];
  if (para?.type !== "paragraph" || para.children === undefined) return false;
  // takeId edits the nodes it trims: copies, until the item is taken.
  const inline = para.children.map((c, i) => (i < 2 ? { ...c } : c));
  const id = takeId(inline);
  if (id === undefined || seen.has(id) || seen.size >= MAX_CRITERIA) {
    return false;
  }
  seen.add(id);
  para.children = inline;
  const last = kids[kids.length - 1];
  const check =
    last.type === "paragraph" && last.children !== undefined
      ? splitCheck(last.children)
      : undefined;
  const body = el("div", "ac-txt", kids);
  if (check !== undefined) {
    body.children?.push(
      el("div", "ac-check", [
        el("span", "ac-check-k", [text(label)]),
        el("span", "ac-check-t", check),
      ]),
    );
  }
  item.children = [el("span", "ac-id", [text(id)]), body];
  item.data = { ...item.data, hProperties: { className: ["ac-item"] } };
  return true;
}

export function markCriteria(tree: CriteriaNode, label: string): void {
  let level = 0; // the section's heading level, 0 outside it
  let found = false;
  const seen = new Set<string>();
  for (const n of tree.children ?? []) {
    if (n.type === "heading") {
      const depth = n.depth ?? 1;
      if (level > 0 && depth <= level) {
        if (found) return;
        level = 0;
      }
      if (level === 0 && HEAD.test(plain(n, 0))) level = depth;
      continue;
    }
    if (level === 0) continue;
    if (mentions(n, 0)) found = true;
    if (n.type !== "list") continue;
    const items = n.children ?? [];
    const marked = items.filter((item) => criterion(item, label, seen)).length;
    // All of them criteria: the list loses its bullets' indent too.
    if (marked > 0 && marked === items.length) {
      n.data = { ...n.data, hProperties: { className: ["ac-list"] } };
    }
  }
}
