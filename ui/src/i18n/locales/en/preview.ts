// The header's Preview button and its list: what of the session can be
// opened in a new tab. Owned by the preview area.
export const preview = {
  button: "Preview",
  buttonHint: "Open the session's dev servers in a new tab",
  // A port is an identifier: passed raw, never grouped.
  port: ":{{port}}",
  listLabel: "Open in a new tab",
  open: "Open in new tab",
  shared: "shared",
  // Read out with the badge: the listener belongs to no session.
  sharedHint: "Started outside a session; every session lists it.",
  portField: "Port",
  portPlaceholder: "Port, e.g. 5173",
  openPort: "Open port",
  portInvalid: "Enter a port from 1 to 65535.",
  openFailed: "The preview could not be opened.",
  popupBlocked: "The browser blocked the new tab. Allow pop-ups for Flow.",
  menuItem: "Preview",
  // Above the list when a signed-out preview page sent the owner here; its
  // first row is what that page asked for (a path or a port).
  fromPreview: "Open the preview from here.",
  asked: "Asked for: {{target}}",
  // A port opened by hand that has no listener yet.
  notListening: "not listening",
  nothingRunning: "No dev server running. Ask the agent to start one.",
  readFailed: "The previews could not be read.",
  // A preview card's port while the sandbox is stopped.
  sandboxDown: "The sandbox is not running.",
  // The list was asked for (a preview page, a card's "+n more") while the
  // sandbox does not run; with the asked target when there is one.
  needsSandbox: "This preview needs the sandbox running.",
  needsSandboxFor: "{{target}}: this preview needs the sandbox running.",
  dismiss: "Dismiss",
  retry: "Try again",
  // The menu row and the dialog of the requests through the session's
  // preview hosts, kept in Flow's memory.
  requests: "Requests",
  requestsShow: "Show",
  requestsTitle: "Preview requests",
  requestsEmpty: "No requests yet. Open a preview to see its traffic here.",
  requestsErrorsEmpty: "No failed requests.",
  requestsErrorsOnly: "Errors only",
  requestsClose: "Close",
  requestsFailed: "The requests could not be read.",
  colTime: "Time",
  colMethod: "Method",
  colPort: "Port",
  colPath: "Path",
  colStatus: "Status",
  colDuration: "ms",
  // Port 0: the session's files.
  filesPort: "files",
};
