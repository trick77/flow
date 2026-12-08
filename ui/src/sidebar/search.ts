import type { SessionSummary } from "../api/types.gen";
import { shortBranch } from "../shell/branch";
import { byActivity, isChild } from "./group";

// A part of a field: matched by a search term or not.
export interface Part {
  text: string;
  hit: boolean;
}

export interface SearchResult {
  session: SessionSummary;
  title: Part[];
  project: Part[];
  branch: Part[];
  // The recap around its first hit; only when a term occurs in it.
  recap?: Part[];
}

// How many sessions the palette lists for an empty query, most recent first.
export const RECENT_LIMIT = 8;
// How many matches it lists at most.
export const MATCH_LIMIT = 50;
// How many archived matches it lists below them.
export const ARCHIVED_LIMIT = 8;

// terms splits a query into lowercase words; an empty query has none.
export function terms(query: string): string[] {
  return query.toLowerCase().split(/\s+/).filter(Boolean);
}

const escape = (s: string) => s.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");

// matcher finds a term case-insensitively in the original text, so its
// offsets are the text's own (lowercasing can change a string's length: "İ"
// becomes two code units).
function matcher(word: string): RegExp {
  return new RegExp(escape(word), "giu");
}

// contains: the term occurs in text, by the same rule highlight marks it.
export function contains(text: string, word: string): boolean {
  return matcher(word).test(text);
}

// highlight cuts text into parts, the occurrences of the terms marked as hits
// (case-insensitive; overlapping occurrences merge into one hit).
export function highlight(text: string, words: readonly string[]): Part[] {
  // hit[i]: code unit i is inside an occurrence of a term.
  const hit = new Array<boolean>(text.length).fill(false);
  for (const w of words) {
    const re = matcher(w);
    let prev = -1;
    for (let m = re.exec(text); m !== null; m = re.exec(text)) {
      // Never the same occurrence twice: whatever the engine does with
      // lastIndex, the loop ends.
      if (m.index <= prev) break;
      prev = m.index;
      hit.fill(true, m.index, m.index + m[0].length);
      // Overlapping occurrences: look again one code point past this one's
      // start. One code unit would land inside a surrogate pair (an emoji),
      // where the u flag finds the same match again.
      re.lastIndex = m.index + ((m[0].codePointAt(0) ?? 0) > 0xffff ? 2 : 1);
    }
  }
  const parts: Part[] = [];
  for (let i = 0; i < text.length;) {
    let j = i;
    while (j < text.length && hit[j] === hit[i]) j++;
    parts.push({ text: text.slice(i, j), hit: hit[i] });
    i = j;
  }
  return parts;
}

const isSpace = (c: string) => /\s/.test(c);
const isHigh = (code: number) => code >= 0xd800 && code <= 0xdbff;
const isLow = (code: number) => code >= 0xdc00 && code <= 0xdfff;

// snippet is the part of text around the first occurrence of the first of
// the words (in their order) that occurs: at most width characters, starting
// about a third of the width before it, cut at word boundaries, with an
// ellipsis where text goes on; every word in it marked. undefined when no
// word occurs.
export function snippet(
  text: string,
  words: readonly string[],
  width = 140,
): Part[] | undefined {
  let first = -1;
  let firstEnd = -1;
  for (const w of words) {
    const m = matcher(w).exec(text);
    if (m) {
      first = m.index;
      firstEnd = m.index + m[0].length;
      break;
    }
  }
  if (first < 0) return undefined;

  // The hit stays in the window's first third, near the end of the text too:
  // the line it shows in cuts its end.
  let start = Math.max(0, first - Math.floor(width / 3));
  const end0 = Math.min(text.length, start + width);
  // A hit longer than the window is shown whole.
  let end = Math.max(end0, firstEnd);
  // Word boundaries: start after a space before the hit, end at a space
  // after it; a word longer than that is cut where it is.
  if (start > 0 && !isSpace(text[start - 1])) {
    const ws = text.slice(start, first).search(/\s/);
    if (ws >= 0) start += ws + 1;
  }
  if (end < text.length && !isSpace(text[end])) {
    const tail = text.slice(firstEnd, end);
    const ws = tail.search(/\s\S*$/);
    if (ws >= 0) end = firstEnd + ws;
  }
  // Never half a surrogate pair at either edge.
  if (start > 0 && isLow(text.charCodeAt(start))) start++;
  if (end < text.length && isHigh(text.charCodeAt(end - 1))) end--;

  const parts = highlight(text.slice(start, end).trim(), words);
  if (start > 0) parts.unshift({ text: "… ", hit: false });
  if (end < text.length) parts.push({ text: " …", hit: false });
  // An ellipsis joins its plain neighbour.
  const merged: Part[] = [];
  for (const p of parts) {
    const last = merged[merged.length - 1];
    if (last && !last.hit && !p.hit) last.text += p.text;
    else merged.push({ ...p });
  }
  return merged;
}

// How many projects the palette lists at most.
export const PROJECT_LIMIT = 8;

export interface ProjectResult {
  projectId: string;
  name: Part[];
}

// searchProjects is the palette's projects, to start a session in: with
// terms, those whose name holds every term, in the list's order; without,
// none, unless withoutQuery (no session to list: the palette would be
// empty), then the first ones.
export function searchProjects(
  projects: readonly { id: string; name: string }[],
  query: string,
  withoutQuery = false,
): ProjectResult[] {
  const words = terms(query);
  if (words.length === 0 && !withoutQuery) return [];
  return projects
    .filter((p) => words.every((w) => contains(p.name, w)))
    .slice(0, PROJECT_LIMIT)
    .map((p) => ({ projectId: p.id, name: highlight(p.name, words) }));
}

// The palette's list and how many sessions matched in all (items holds at
// most MATCH_LIMIT of them).
export interface SearchResults {
  items: SearchResult[];
  total: number;
}

// searchSessions is the palette's list, main sessions only. Without terms: the most recently
// active sessions. With terms: the sessions where every term occurs in the
// title, the project name, the branch or the recap (case-insensitive); those
// with more of the terms in the title first, then those that match without
// their recap, then by recency. Without terms no result carries a recap.
// recapWidth: the recap snippet's width (snippet).
export function searchSessions(
  sessions: readonly SessionSummary[],
  projectName: (projectId: string) => string,
  query: string,
  recapWidth?: number,
): SearchResults {
  const words = terms(query);
  // A term the row shows already: in its title, project or branch (project:
  // what projectName returns, the text the row shows). A pending title still
  // matches but shows the placeholder (useSessionTitle).
  const showsTerm = (s: SessionSummary, project: string) => (w: string) =>
    (!s.titlePending && contains(s.title, w)) ||
    contains(project, w) ||
    contains(s.branch, w);
  const result = (s: SessionSummary): SearchResult => {
    const project = projectName(s.projectId);
    // The snippet centres on what the recap adds: the terms the row does
    // not show come first.
    const shown = showsTerm(s, project);
    const order = [...words.filter((w) => !shown(w)), ...words.filter(shown)];
    const recap = snippet(s.recap ?? "", order, recapWidth);
    return {
      session: s,
      title: highlight(s.title, words),
      project: highlight(project, words),
      // Shown without Flow's prefix; the match below still runs on the full
      // branch, so "flow/x" finds it.
      branch: highlight(shortBranch(s.branch), words),
      ...(recap && { recap }),
    };
  };
  const mains = sessions.filter((s) => !isChild(s));
  if (words.length === 0) {
    const items = mains.sort(byActivity).slice(0, RECENT_LIMIT).map(result);
    return { items, total: items.length };
  }
  const scored: { s: SessionSummary; inTitle: number; byRecap: number }[] = [];
  for (const s of mains) {
    const recap = s.recap ?? "";
    const inTitle = words.filter((w) => contains(s.title, w)).length;
    const shown = showsTerm(s, projectName(s.projectId));
    if (
      words.every((w) => shown(w) || contains(s.title, w) || contains(recap, w))
    ) {
      scored.push({ s, inTitle, byRecap: words.every(shown) ? 0 : 1 });
    }
  }
  // More of the terms in the title ranks higher; then the sessions that
  // match without their recap; ties go by recency.
  scored.sort(
    (a, b) =>
      b.inTitle - a.inTitle || a.byRecap - b.byRecap || byActivity(a.s, b.s),
  );
  return {
    items: scored.slice(0, MATCH_LIMIT).map(({ s }) => result(s)),
    total: scored.length,
  };
}
