// The header's Preview button and its list: what of the session can be
// opened in a new tab. Owned by the preview area.
export const preview = {
  button: "Preview",
  buttonHint: "Open the session's dev servers in a new tab",
  // The button's hint with one thing to open (a port or a file's label).
  openOne: "Open {{target}} in a new tab",
  // The same where it is an image, which opens in Flow.
  viewOne: "View {{target}}",
  // A port is an identifier: passed raw, never grouped.
  port: ":{{port}}",
  listLabel: "Open in a new tab",
  // The list's sections, with files in it: the ports, the course's mock
  // pages, the files the newest answer named. An older answer is a row of its
  // time (earlierAnswer without one) and what it holds.
  devServers: "Dev servers",
  mockPages: "Mock pages",
  latestAnswer: "Latest answer",
  earlierAnswer: "Earlier answer",
  groupImages_one: "{{n}} image",
  groupImages_other: "{{n}} images",
  groupFiles_one: "{{n}} file",
  groupFiles_other: "{{n}} files",
  open: "Open in new tab",
  shared: "Shared",
  // Read out with the badge: the listener belongs to no session.
  sharedHint: "Started outside a session; every session lists it.",
  openFailed: "The preview could not be opened.",
  popupBlocked: "The browser blocked the new tab. Allow pop-ups for Flow.",
  menuItem: "Preview",
  // Above the list when a signed-out preview page sent the owner here; its
  // first row is what that page asked for (a path or a port).
  fromPreview: "Open the preview from here.",
  asked: "Asked for: {{target}}",
  nothingRunning: "No dev server running. Ask the agent to start one.",
  readFailed: "The previews could not be read.",
  // A preview card's port while the sandbox is stopped.
  sandboxDown: "The sandbox is not running.",
  // The list was asked for (a preview page, a card's "+n more") while the
  // sandbox does not run; with the asked target when there is one.
  needsSandbox: "This preview needs the sandbox running.",
  needsSandboxFor: "{{target}}: this preview needs the sandbox running.",
  retry: "Try again",
  // An image's tile and the viewer it opens. The last tile of many counts
  // the images not shown, read out as moreImages.
  moreCount: "+{{n}}",
  moreImages_one: "Show {{n}} more image",
  moreImages_other: "Show {{n}} more images",
  imageFailed: "Image not available",
  viewerCount: "{{n}} / {{total}}",
  viewerPrevious: "Previous image",
  viewerNext: "Next image",
  viewerClose: "Close",
  viewerKeys: "Left / Right: previous / next · Esc: close",
};
