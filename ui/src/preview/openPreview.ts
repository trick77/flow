import { createPreviewTicket, errorCode } from "../api";
import type { ErrorCode, PreviewTicket } from "../api/types.gen";

// OpenResult: the tab got its ticket, the browser blocked the tab, or the
// error that closed it again.
export type OpenResult = "opened" | "blocked" | ErrorCode;

// openInTab opens an empty tab at once, inside the click (Safari blocks a
// window.open after an await), cuts it from Flow's window and points it at
// the ticket once ticket() gives one. A refused ticket closes the tab. A
// blocked tab is not retried after the await: the blocker refuses that one
// too, outside the click.
export function openInTab(
  ticket: () => Promise<PreviewTicket>,
): Promise<OpenResult> {
  const w = window.open("", "_blank");
  if (!w) return Promise.resolve("blocked");
  w.opener = null;
  return ticket().then(
    (tk): OpenResult => {
      w.location.href = tk.url;
      return "opened";
    },
    (err: unknown): OpenResult => {
      w.close();
      return errorCode(err);
    },
  );
}

// openPreview opens the session's port (to: the path it lands on) in a new
// tab through a one-use ticket that signs the browser in to the port's own
// origin. Call it inside the click.
export function openPreview(
  sessionId: string,
  port: number,
  to?: string,
): Promise<OpenResult> {
  return openInTab(() => createPreviewTicket(sessionId, port, to));
}

// parsePort reads a port number typed by the owner: 1 to 65535, digits only.
export function parsePort(text: string): number | null {
  const s = text.trim();
  if (!/^\d{1,5}$/.test(s)) return null;
  const n = Number(s);
  return n >= 1 && n <= 65535 ? n : null;
}
