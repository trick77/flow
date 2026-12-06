import { type MouseEvent, type ReactNode } from "react";
import { useTranslation } from "react-i18next";

import { clear, show } from "../notify";
import { openPreview } from "../preview/openPreview";
import { usePreviewSession } from "../preview/PreviewContext";
import { parsePreviewLink, trimUrl } from "../preview/previewLink";

// A small Markdown renderer for assistant text: paragraphs, headings, fenced
// code, pipe tables, bullet and numbered lists; inline code, bold, italics,
// http(s) links and bare http(s) addresses. It builds React nodes, never HTML strings, and copes with
// half-written text (an open fence, a table without its separator yet).

type Align = "left" | "right" | "center" | undefined;

type Block =
  | { type: "p"; text: string }
  | { type: "h"; text: string }
  | { type: "code"; lang: string; code: string }
  | { type: "table"; head: string[]; align: Align[]; rows: string[][] }
  | { type: "ul"; items: string[] }
  | { type: "ol"; items: string[]; start: number };

const FENCE = /^\s{0,3}(`{3,}|~{3,})\s*([\w+#.-]*)/;
const HEADING = /^\s{0,3}#{1,6}\s+(.*?)\s*#*\s*$/;
// The item text is the last group; NUMBERED also captures the number.
const BULLET = /^\s{0,3}[-*+]\s+(.*)$/;
const NUMBERED = /^\s{0,3}(\d{1,9})[.)]\s+(.*)$/;
const TABLE_SEP = /^\s*\|?\s*:?-+:?\s*(\|\s*:?-+:?\s*)*\|?\s*$/;

function cells(line: string): string[] {
  let s = line.trim();
  if (s.startsWith("|")) s = s.slice(1);
  if (s.endsWith("|") && !s.endsWith("\\|")) s = s.slice(0, -1);
  return s.split(/(?<!\\)\|/).map((c) => c.trim().replace(/\\\|/g, "|"));
}

function alignOf(sep: string): Align {
  const s = sep.trim();
  const left = s.startsWith(":");
  const right = s.endsWith(":");
  if (left && right) return "center";
  if (right) return "right";
  if (left) return "left";
  return undefined;
}

function isTableStart(lines: string[], i: number): boolean {
  return (
    lines[i].includes("|") &&
    i + 1 < lines.length &&
    lines[i + 1].includes("-") &&
    TABLE_SEP.test(lines[i + 1])
  );
}

function startsBlock(lines: string[], i: number): boolean {
  const l = lines[i];
  return (
    FENCE.test(l) ||
    HEADING.test(l) ||
    BULLET.test(l) ||
    NUMBERED.test(l) ||
    isTableStart(lines, i)
  );
}

export function parseBlocks(src: string): Block[] {
  const lines = src.replace(/\r\n?/g, "\n").split("\n");
  const blocks: Block[] = [];
  let i = 0;
  while (i < lines.length) {
    const line = lines[i];
    if (line.trim() === "") {
      i++;
      continue;
    }
    const fence = FENCE.exec(line);
    if (fence) {
      const marker = fence[1];
      // Only a run of the same character, at least as long, and nothing
      // after it closes: a fenced example inside the block (```js) does not.
      const closing = new RegExp(`^\\s*${marker[0]}{${marker.length},}\\s*$`);
      const body: string[] = [];
      i++;
      while (i < lines.length && !closing.test(lines[i])) {
        body.push(lines[i]);
        i++;
      }
      i++; // the closing fence, or past the end of half-written text
      blocks.push({ type: "code", lang: fence[2], code: body.join("\n") });
      continue;
    }
    const heading = HEADING.exec(line);
    if (heading) {
      blocks.push({ type: "h", text: heading[1] });
      i++;
      continue;
    }
    if (isTableStart(lines, i)) {
      const head = cells(line);
      const align = cells(lines[i + 1]).map(alignOf);
      const rows: string[][] = [];
      i += 2;
      while (
        i < lines.length &&
        lines[i].includes("|") &&
        lines[i].trim() !== ""
      ) {
        rows.push(cells(lines[i]));
        i++;
      }
      blocks.push({ type: "table", head, align, rows });
      continue;
    }
    const listRe = BULLET.test(line)
      ? BULLET
      : NUMBERED.test(line)
        ? NUMBERED
        : null;
    if (listRe) {
      const items: string[] = [];
      while (i < lines.length) {
        if (lines[i].trim() === "") {
          // A loose list: blank lines between items keep one list going.
          let next = i + 1;
          while (next < lines.length && lines[next].trim() === "") next++;
          if (next < lines.length && listRe.test(lines[next])) {
            i = next;
            continue;
          }
          break;
        }
        const m = listRe.exec(lines[i]);
        if (m) {
          items.push(m[m.length - 1]);
        } else if (startsBlock(lines, i)) {
          break;
        } else {
          // A continuation line of the item above.
          items[items.length - 1] += " " + lines[i].trim();
        }
        i++;
      }
      if (listRe === BULLET) {
        blocks.push({ type: "ul", items });
      } else {
        const start = Number(NUMBERED.exec(line)?.[1] ?? "1");
        blocks.push({ type: "ol", items, start });
      }
      continue;
    }
    const para: string[] = [line.trim()];
    i++;
    while (
      i < lines.length &&
      lines[i].trim() !== "" &&
      !startsBlock(lines, i)
    ) {
      para.push(lines[i].trim());
      i++;
    }
    blocks.push({ type: "p", text: para.join(" ") });
  }
  return blocks;
}

const INLINE =
  /(`+)([^`]|[^`][\s\S]*?[^`])\1(?!`)|\*\*(.+?)\*\*|__(.+?)__|\*(\S(?:.*?\S)?)\*|\b_(\S(?:.*?\S)?)_\b|\[([^\]]+)\]\((https?:\/\/[^\s)]+)\)|(https?:\/\/[^\s<>"'`]+)/g;

// Link opens an address in a new tab. One of the session's preview hosts
// opens through openPreview instead, on a click and a middle click: signed
// in, landing on its path. A failed open says why in a notice. Outside
// a session (no PreviewProvider) every link is a plain one.
// A preview link sends a referrer (rel without noreferrer): a navigation the
// browser makes itself (the context menu's "Open in new tab", a copied
// address) then carries Flow's origin as Referer, which the preview host's
// site rule admits; with neither Origin nor Referer it refuses a cross-site
// navigation before looking at the cookie.
function Link({ href, children }: { href: string; children: ReactNode }) {
  const { t } = useTranslation("preview");
  const session = usePreviewSession();
  const link = session ? parsePreviewLink(href, session.short) : null;
  const open = (e: MouseEvent<HTMLAnchorElement>) => {
    if (!session || !link) return;
    e.preventDefault();
    // The session's opens share one notice slot: another open takes the
    // old failure down.
    const slot = `preview-open-${session.sessionId}`;
    clear(slot);
    void openPreview(session.sessionId, link.port, link.to).then((r) => {
      if (r === "opened") return;
      show(slot, {
        title: t("actionFailed", { ns: "sidebar" }),
        body:
          r === "blocked"
            ? t("popupBlocked")
            : `${t("openFailed")} ${t(r, { ns: "errors" })}`,
        icon: "alert",
        error: true,
      });
    });
  };
  // The middle button: auxclick, not click.
  const onAuxClick = (e: MouseEvent<HTMLAnchorElement>) => {
    if (e.button === 1) open(e);
  };
  return (
    <a
      href={href}
      target="_blank"
      rel={link ? "noopener" : "noopener noreferrer"}
      onClick={link ? open : undefined}
      onAuxClick={link ? onAuxClick : undefined}
    >
      {children}
    </a>
  );
}

// renderInline turns one line of text into nodes; keys are prefixed with key.
// links: bare addresses become links; off inside a link's own text, which
// must not hold a second link.
export function renderInline(
  text: string,
  key = "i",
  links = true,
): ReactNode[] {
  const out: ReactNode[] = [];
  let last = 0;
  let n = 0;
  for (const m of text.matchAll(INLINE)) {
    const at = m.index ?? 0;
    if (at > last) out.push(text.slice(last, at));
    const k = `${key}.${n++}`;
    if (m[1] !== undefined) {
      out.push(
        <code key={k}>
          {m[2].trim() === "" ? m[2] : m[2].replace(/^ (.*) $/, "$1")}
        </code>,
      );
    } else if (m[3] !== undefined || m[4] !== undefined) {
      out.push(<strong key={k}>{renderInline(m[3] ?? m[4], k, links)}</strong>);
    } else if (m[5] !== undefined || m[6] !== undefined) {
      out.push(<em key={k}>{renderInline(m[5] ?? m[6], k, links)}</em>);
    } else if (!links) {
      // Inside a link's text: an address or a link is text.
      out.push(m[0]);
    } else if (m[9] !== undefined) {
      // A bare address: the sentence's punctuation after it stays text.
      const url = trimUrl(m[9]);
      out.push(
        <Link key={k} href={url}>
          {url}
        </Link>,
      );
      if (url.length < m[9].length) out.push(m[9].slice(url.length));
    } else {
      out.push(
        <Link key={k} href={m[8]}>
          {renderInline(m[7], k, false)}
        </Link>,
      );
    }
    last = at + m[0].length;
  }
  if (last < text.length) out.push(text.slice(last));
  return out;
}

function renderBlock(b: Block, i: number): ReactNode {
  const k = `b${i}`;
  switch (b.type) {
    case "p":
      return <p key={k}>{renderInline(b.text, k)}</p>;
    case "h":
      return <h4 key={k}>{renderInline(b.text, k)}</h4>;
    case "code":
      return (
        <div key={k} className="code-wrap">
          {b.lang !== "" && <span className="code-lang">{b.lang}</span>}
          <pre>
            <code>{b.code}</code>
          </pre>
        </div>
      );
    case "table":
      return (
        <div key={k} className="tbl">
          <table>
            <thead>
              <tr>
                {b.head.map((c, j) => (
                  <th key={j} style={{ textAlign: b.align[j] }}>
                    {renderInline(c, `${k}.h${j}`)}
                  </th>
                ))}
              </tr>
            </thead>
            <tbody>
              {b.rows.map((row, r) => (
                <tr key={r}>
                  {b.head.map((_, j) => (
                    <td key={j} style={{ textAlign: b.align[j] }}>
                      {renderInline(row[j] ?? "", `${k}.${r}.${j}`)}
                    </td>
                  ))}
                </tr>
              ))}
            </tbody>
          </table>
        </div>
      );
    case "ul":
    case "ol": {
      const items = b.items.map((item, j) => (
        <li key={j}>{renderInline(item, `${k}.${j}`)}</li>
      ));
      if (b.type === "ul") return <ul key={k}>{items}</ul>;
      return (
        <ol key={k} start={b.start !== 1 ? b.start : undefined}>
          {items}
        </ol>
      );
    }
  }
}

export function Markdown({ text }: { text: string }) {
  return <>{parseBlocks(text).map(renderBlock)}</>;
}
