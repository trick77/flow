// Spans is a plain line whose `code` shows as code. No Markdown: a line of a
// spec or of a check is not to make links, lists or headings here.
export function Spans({ text }: { text: string }) {
  return text
    .split(/`([^`]+)`/)
    .map((s, i) => (i % 2 ? <code key={i}>{s}</code> : s));
}
