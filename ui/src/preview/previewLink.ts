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

// findUrls lists the http(s) addresses in text, trailing punctuation cut off.
export function findUrls(text: string): string[] {
  const out: string[] = [];
  for (const m of text.matchAll(BARE_URL)) {
    const u = trimUrl(m[0]);
    if (u.length > "https://".length) out.push(u);
  }
  return out;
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
