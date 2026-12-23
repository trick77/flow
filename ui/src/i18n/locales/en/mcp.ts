// The central MCP servers: their section in Settings and the switches on
// each project card.
export const mcp = {
  // Settings section
  section: "MCP servers",
  sectionHint:
    "HTTP MCP servers the sessions get next to flow, switched on per project.",
  noteHttp:
    "HTTP servers only, with a token in a header. Servers that need OAuth are not supported yet.",
  noteProjects:
    "A server is active only in the projects where it is switched on, on the Projects page. The one chosen under Signals is not offered there.",
  noteEgress:
    "Saving a server adds a global network allow rule for its host. The rule stays when the server is deleted.",
  noteRestart: "Sessions pick up a change at their next agent start.",
  loadFailed: "The MCP servers could not be read.",
  empty: "No MCP server yet.",
  // Header values: a secret one is never shown.
  redacted: "••••••",
  headersNone: "No headers",
  activeIn: "Active in {{projects}}",
  activeNone: "Active in no project",
  signalSessions: "Loaded in signal sessions",
  lastSeen: "Last report {{time}}",
  notSeen: "not seen yet",
  statusConnected: "connected",
  statusFailed: "failed",
  statusNeedsAuth: "needs auth",
  statusPending: "pending",
  statusDisabled: "disabled",
  statusUnknown: "unknown",
  edit: "Edit",
  remove: "Remove",
  removing: "Removing…",
  confirmRemove:
    'Remove "{{name}}"? Its network allow rule stays; remove it under Network.',
  cancel: "Cancel",
  // The form
  new: "New MCP server",
  editing: "Edit {{name}}",
  name: "Name",
  namePlaceholder: "github",
  nameHint:
    "A letter first, then letters, 0-9, _ or -; not flow. Agents see it in lower case.",
  url: "URL",
  urlPlaceholder: "https://api.example.com/mcp",
  urlHint: "HTTPS; HTTP only to localhost or a private address.",
  token: "Bearer token",
  tokenHint:
    "Sent as Authorization: Bearer …, stored sealed. Another scheme: type it in full, e.g. Basic ….",
  tokenRemove: "Remove token",
  tokenClash:
    "The bearer token already sets Authorization: remove this header or the token.",
  headers: "Headers",
  headerName: "Header name",
  headerNamePlaceholder: "X-Api-Key",
  headerValue: "Value",
  headerValuePlaceholder: "Value",
  headerUnchanged: "Unchanged",
  headerSecret: "Secret",
  headerSecretHint: "Stored sealed, never shown again.",
  headerRevealHint:
    "Not secret any more: type the value, the stored one is not shown.",
  headerRemove: "Remove header {{n}}",
  addHeader: "Add header",
  add: "Add server",
  adding: "Adding…",
  save: "Save",
  saving: "Saving…",
  nameTaken: "Another MCP server has this name.",
  invalidNameFormat: "A letter first, then up to 47 letters, 0-9, _ or -.",
  invalidNameReserved:
    "The name flow, in any case, is Flow's own MCP server's.",
  invalidUrlFormat: "Not a URL.",
  invalidUrlScheme: "The URL must start with https://.",
  invalidUrlHost: "The URL needs a plain host name, no wildcard.",
  invalidUrlUserinfo: "No user or password in the URL; use a header.",
  invalidUrlQuery: "No query or fragment in the URL; put a token in a header.",
  invalidUrlPublicIp: "A host name, not a public IP address.",
  invalidUrlHttp: "HTTP only to localhost or a private address; use HTTPS.",
  invalidUrlEgress:
    "The network rules cannot allow this host: it needs a full host name, and no deny rule may cover it.",
  invalidHeaderName: "A header name is not valid.",
  invalidHeaderDuplicate: "Two headers have the same name.",
  invalidHeaderValue: "A header value has a line break.",
  invalidHeaderMissing: "A header has no value.",
  // Project card
  projectLabel: "MCP servers",
  projectGroup: "MCP servers in {{name}}",
  projectEmpty: "None to switch on: add one in Settings.",
  projectSignal: "Signal sessions load it anyway.",
  projectLoadFailed: "Could not read the MCP servers.",
} as const;
