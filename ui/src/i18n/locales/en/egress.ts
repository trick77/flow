// The sandbox's way out: the Network section in Settings, its page, the ask
// banner and the line in a project's delete dialog. Owned by the egress area.
export const egress = {
  // Settings section
  section: "Network",
  sectionHint:
    "The sandbox reaches the internet only through Flow, with one list for the whole sandbox.",
  lock: "Egress lock",
  stateLocked: "active",
  stateNotLocked: "not locked",
  stateProxyDown: "proxy not running",
  stateUnknown: "unknown",
  stateOff: "off",
  hintLocked:
    "Everything goes through Flow's proxy; the host firewall refuses the rest.",
  hintNotLocked:
    "The sandbox also reaches the internet past Flow. Run host-setup.sh with EGRESS_LOCK=1 on the host.",
  hintProxyDown: "The sandbox has no way out through Flow: {{reason}}",
  hintUnknown: "Not known now: {{reason}}",
  hintOff:
    "The sandbox reaches the internet directly. Set BACKEND_EGRESS_PROXY=1 to send it through Flow.",
  checked: "Checked {{time}}.",
  // Beside the lock's state: asks the sandbox at once.
  checkNow: "Check now",
  checking: "Checking…",
  // The last state stays shown above it.
  checkFailed: "Could not check now: {{reason}}",
  today:
    "Today: {{connections}} connections, {{blocked}} blocked, {{waiting}} waiting for you.",
  unknownHosts: "Unknown hosts",
  modeOff: "Off",
  modeAsk: "Ask",
  modeStrict: "Strict",
  modeOffHint:
    "Everything is allowed and logged. LAN, host and cloud metadata stay out.",
  modeAskHint:
    "A banner asks you. The connection waits up to 25 s, then is refused; the question stays open 10 min and your answer counts for the next try.",
  modeStrictHint: "Only listed hosts. Everything else is refused at once.",
  modeFailed: "The mode was not changed.",
  manage: "Manage hosts",
  counts: "{{allowed}} allowed · {{blocked}} blocked · {{builtin}} built-in",
  loadFailed: "The network settings could not be loaded.",
  retry: "Retry",
  loading: "Loading…",

  // Network page
  title: "Network",
  lead: "Hosts the sandbox may reach. One list for the whole sandbox; «first asked by» only says which project asked first.",
  backToSettings: "Settings",
  tabs: "Host lists",
  tabAllowed: "Allowed",
  tabBlocked: "Blocked",
  tabUnapproved: "Unapproved",
  tabRecent: "Recent",
  tabBuiltin: "Built-in",
  filter: "Filter hosts or projects",
  colHost: "Host · holds for the whole sandbox",
  colFirst: "First asked by",
  colUsed: "Last used",
  none: "—",
  never: "never",
  // A rule answered in the banner for a question no session named.
  howAskedSandbox: "asked by the sandbox",
  howByHand: "added by hand",
  anyPort: "443 and 80",
  port: "port {{port}}",
  remove: "Remove",
  unblock: "Unblock",
  removeLabel: "Remove {{host}}",
  unblockLabel: "Unblock {{host}}",
  confirmRemove:
    "Remove {{host}} for the whole sandbox? The next connection from any project asks you again.",
  confirmUnblock:
    "Unblock {{host}} for the whole sandbox? The next connection asks you again.",
  cancel: "Cancel",
  nothing: "Nothing matches.",
  emptyAllowed: "No host allowed yet beyond the built-in list.",
  emptyBlocked: "No host blocked.",
  emptyRecent: "Nothing reached or tried in the last 7 days.",
  addHost: "Host",
  addAllowPlaceholder: "host to allow, e.g. api.example.com",
  addBlockPlaceholder: "host to block, e.g. *.ngrok.io",
  addPort: "Port",
  addPortPlaceholder: "port",
  allow: "Allow",
  block: "Block",
  addHint:
    "Exact host, *.domain (any depth) or a name like build*.example.com (* inside the first label only). Port optional, otherwise 443 and 80.",
  addBlockHint:
    "Exact host, *.domain (any depth) or a name like build*.example.com (* inside the first label only), port optional, otherwise 443 and 80. Or an IPv4 address or network such as 203.0.113.0/24: refused after resolution in every mode, even for an allowed host.",
  ipv6: "Flow's proxy dials IPv4 only.",
  invalidPattern:
    "Not a host, *.domain, name like build*.example.com or IPv4 network.",
  // Above a list: rules differing only in a number in their first label.
  mergeLine_one: "{{n}} rule fits",
  mergeLine_other: "{{n}} rules fit",
  merge: "Merge into one",
  address: "address",
  everyPort: "every port",
  own: "Flow's own address",
  ownFrom: "Flow's own address, from {{name}}",
  ownLabel: "Always refused",
  actionFailed: "That did not work.",
  recentHost: "Host",
  recentResult: "Result",
  recentFrom: "Asked from",
  recentCount: "7 days",
  recentLast: "Last",
  recentActions: "Actions",
  recentNote:
    "Every host the sandbox reached or tried, per day, kept 30 days; this list shows the last 7.",
  emptyUnapproved: "No host without a rule in the last 7 days.",
  unapprovedNote:
    "Hosts without a rule from the last 7 days: let through unlisted, refused or waiting for an answer. Allow or block them here. Generated host names of one domain stand as one row; Allow there allows the whole pattern.",
  unapprovedCapped: "Showing {{shown}} of {{total}}.",
  // One row for the generated names of one domain and port, opened by its toggle.
  groupHosts_one: "{{n}} host",
  groupHosts_other: "{{n}} hosts",
  groupShow: "Show hosts of {{pattern}}",
  groupHide: "Hide hosts of {{pattern}}",
  allowPattern: "Allow {{pattern}}",
  resultBuiltin: "built-in",
  resultAllowed: "allowed",
  resultUnlisted: "unlisted",
  resultBlocked: "blocked",
  resultRefused: "refused",
  resultWaiting: "waiting",
  fromUnknown: "unknown",
  builtinNote:
    "Built into Flow: what agents, package managers and GitHub need. Always allowed, can't be removed here.",

  // Ask banner
  asks: "Network questions",
  sandbox: "The sandbox",
  wantsToReach: "{{who}} wants to reach",
  askDetailSession:
    "Always allow holds for the whole sandbox; {{project}} is noted as the project that asked first.",
  askDetailSandbox:
    "No session named itself (OpenCode, Docker or flowd). Saved without a project.",
  always: "Always allow",
  // Offered for a generated host name at once, or when an allowed host or
  // another question differs only in a number in its first label.
  alwaysPattern: "Always allow {{pattern}}",
  onlyHost: "Only this host",
  hour: "Allow for 1 h",
  answerBlock: "Block",
  left: "{{time}} left",
  answerFailed: "The answer was not taken: {{reason}}",

  // A project's delete dialog
  deleteRules_one:
    "{{n}} network rule {{name}} asked for first goes with it: {{hosts}}. It holds for the whole sandbox: another project's next connection to it asks you again.",
  deleteRules_other:
    "{{n}} network rules {{name}} asked for first go with it: {{hosts}}. They hold for the whole sandbox: another project's next connection to one asks you again.",
  ruleAllowed: "{{host}} (allowed)",
  ruleBlocked: "{{host}} (blocked)",
} as const;
