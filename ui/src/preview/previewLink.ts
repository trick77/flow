// Preview addresses: preview-<short>-<port>.<domain>[:port], short the
// session's short id, port 0 the files of the session's directory
// (backend/internal/preview).

const SHORT_LEN = 12;
const HEX = /^[0-9a-f]+$/;
const LABEL = /^preview-([0-9a-f]{12})-(0|[1-9]\d{0,4})$/;

// shortId is a session's short id, the last 12 hex digits of its id (a
// UUIDv7's random last group); "" for an id that does not end in them.
export function shortId(sessionId: string): string {
  const id = sessionId.toLowerCase();
  if (id.length < SHORT_LEN) return "";
  const tail = id.slice(-SHORT_LEN);
  return HEX.test(tail) ? tail : "";
}

// parseLabel reads a preview host's first label, preview-<short>-<port>.
export function parseLabel(
  label: string,
): { short: string; port: number } | null {
  const m = LABEL.exec(label.toLowerCase());
  if (!m) return null;
  const port = Number(m[2]);
  return port <= 65535 ? { short: m[1], port } : null;
}

// PreviewLink is a preview address of one session: the port it serves (0:
// files) and the path it lands on (to: pathname + search + fragment).
export interface PreviewLink {
  port: number;
  to: string;
  url: string;
}

// parsePreviewUrl reads url as a preview address of any session, short its
// short id; null for any other address.
export function parsePreviewUrl(
  url: string,
): (PreviewLink & { short: string }) | null {
  let u: URL;
  try {
    u = new URL(url);
  } catch {
    return null;
  }
  if (u.protocol !== "http:" && u.protocol !== "https:") return null;
  const label = parseLabel(u.hostname.split(".")[0] ?? "");
  if (!label) return null;
  return { ...label, to: u.pathname + u.search + u.hash, url };
}

// parsePreviewLink reads url as a preview address of the session with the
// short id short; null for any other address.
export function parsePreviewLink(
  url: string,
  short: string,
): PreviewLink | null {
  const link = parsePreviewUrl(url);
  if (link?.short !== short) return null;
  return { port: link.port, to: link.to, url };
}

// Characters a bare address does not end in: the sentence's punctuation or
// the Markdown around it.
const TRAILING = /[.,;:!?'"*_)\]}>]+$/;

// trimUrl cuts the punctuation off a bare address's end; a closing paren
// stays when the address opened one.
export function trimUrl(raw: string): string {
  let s = raw.replace(TRAILING, "");
  // Give back the closing parens the address itself opened.
  const rest = raw.slice(s.length);
  for (const c of rest) {
    if (c !== ")") break;
    const open = s.split("(").length - 1;
    const close = s.split(")").length - 1;
    if (open <= close) break;
    s += c;
  }
  return s;
}

// A bare address in text, before trimUrl. It ends at "](": a Markdown link
// with its address as the label holds two.
export const BARE_URL = /https?:\/\/(?:(?!\]\()[^\s<>"'`])+/g;

// FoundLink is an address in a text; title: the text of the Markdown link it
// is the target of, none for a bare address.
export interface FoundLink {
  url: string;
  title?: string;
}

// findLinks lists the http(s) addresses in text in its order, trailing
// punctuation cut off.
export function findLinks(text: string): FoundLink[] {
  const out: FoundLink[] = [];
  for (const m of text.matchAll(BARE_URL)) {
    const url = trimUrl(m[0]);
    if (url.length <= "https://".length) continue;
    const title = linkTitle(linkLabel(text, m.index));
    out.push(title === "" ? { url } : { url, title });
  }
  return out;
}

// findUrls lists the addresses alone.
export function findUrls(text: string): string[] {
  return findLinks(text).map((l) => l.url);
}

// linkLabel is the raw label of the Markdown link whose target starts at
// index at of text: [label](target or [label](<target; "" without one.
function linkLabel(text: string, at: number): string {
  let i = at - 1;
  if (text[i] === "<") i--;
  while (text[i] === " ") i--;
  if (text[i] !== "(" || text[i - 1] !== "]") return "";
  const end = i - 1;
  // Back to the bracket that opens the label; pairs inside belong to it.
  let depth = 0;
  for (i = end; i >= 0; i--) {
    // A blank line ends the paragraph, and with it any link.
    if (text[i] === "\n" && text[i - 1] === "\n") return "";
    if ((text[i] !== "[" && text[i] !== "]") || text[i - 1] === "\\") continue;
    depth += text[i] === "]" ? 1 : -1;
    if (depth === 0) return text.slice(i + 1, end);
  }
  return "";
}

// Emphasis around a whole label, not around two parts of it.
const EMPHASIS = /^(\*{1,3}|_{1,3}|~~)((?:(?!\1).)+)\1$/;
const CODE = /^(`+)((?:(?!\1).)+)\1$/;

// linkTitle is a link's label as plain text; "" for one that is itself an
// address, which names nothing.
function linkTitle(label: string): string {
  let s = label
    // An image as the label: its alt text.
    .replace(/!\[([^\]]*)\]\([^)]*\)/g, "$1")
    .replace(/\s+/g, " ")
    .trim();
  for (let m = EMPHASIS.exec(s); m; m = EMPHASIS.exec(s)) s = m[2].trim();
  const code = CODE.exec(s);
  // Code is literal, a backslash in it escapes nothing.
  s = code ? code[2].trim() : s.replace(/\\([[\]*_`~\\])/g, "$1");
  return /^<?https?:\/\/\S*$/i.test(s) ? "" : s;
}

// The files Flow shows as images itself, the ones its image route serves
// (backend/internal/preview). Not svg: it can carry script.
export const IMAGE_EXTENSIONS = ["png", "jpg", "jpeg", "gif", "webp"];

// isImagePath tells whether to (path, query and fragment) names an image.
export function isImagePath(to: string): boolean {
  const path = to.split(/[?#]/)[0].toLowerCase();
  return IMAGE_EXTENSIONS.some((ext) => path.endsWith(`.${ext}`));
}

// fileLabel names a file by the last two segments of its path, decoded.
export function fileLabel(to: string): string {
  const path = to.split(/[?#]/)[0];
  const parts = path.split("/").filter((p) => p !== "");
  const tail = parts.slice(-2).map((p) => {
    try {
      return decodeURIComponent(p);
    } catch {
      return p;
    }
  });
  return tail.length > 0 ? tail.join("/") : "/";
}
