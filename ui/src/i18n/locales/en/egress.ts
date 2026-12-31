// The sandbox's way out: the Network page, the ask banner and the line in a
// project's delete dialog. Owned by the egress area.
export const egress = {
  // The page's head: the lock's state and the mode for unknown hosts
  lock: "Egress lock",
  stateLocked: "Active",
  stateNotLocked: "Not locked",
  stateProxyDown: "Proxy not running",
  stateUnknown: "Unknown",
  stateOff: "Off",
  // The active lock's one is the pill's tooltip, the others stand below it.
  hintLocked:
    "Everything goes through Flow's proxy; the host firewall refuses the rest.",
  hintNotLocked:
    "The sandbox also reaches the internet past Flow. Run host-setup.sh with EGRESS_LOCK=1 on the host.",
  hintProxyDown: "The sandbox has no way out through Flow: {{reason}}",
  hintUnknown: "Not known now: {{reason}}",
  hintOff:
    "The sandbox reaches the internet directly. Set BACKEND_EGRESS_PROXY=1 to send it through Flow.",
  checked: "checked {{time}}",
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
  loadFailed: "The network settings could not be loaded.",
  retry: "Retry",
  loading: "Loading…",

  // Network page
  title: "Network",
  lead: "Hosts the sandbox may reach. One list for the whole sandbox, whichever project asked.",
  tabs: "Host lists",
  tabAllowed: "Allowed",
  tabBlocked: "Blocked",
  tabUnapproved: "To decide",
  tabRecent: "Activity",
  tabBuiltin: "Built-in",
  // Tab marks: how many hosts to decide are new, and the dot's words.
  tabNew: "{{n}} new",
  tabChanged: "Changed since you last looked at it",
  // The one search above the tabs.
  find: "Find a host in every list",
  found_one: "{{n}} host found across all lists",
  found_other: "{{n}} hosts found across all lists",
  clearFind: "Clear search",
  colStands: "Where it stands",
  standsDecide: "To decide",
  standsAllowed: "Allowed",
  standsHour: "Allowed until {{time}}",
  standsBlocked: "Blocked",
  standsBuiltin: "Built-in",
  standsSeen: "Seen only",
  // Under Seen only, and under a host a wider rule decides.
  seenOnly: "no rule, on Activity",
  byWider: "by a wider rule",
  colHost: "Host",
  // After colHost and a middot.
  colHostWhole: "holds for the whole sandbox",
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
  allowHour: "Allow 1 h",
  block: "Block",
  addHint:
    "Exact host, *.domain (any depth) or a name like build*.example.com (* inside the first label only). Port optional, otherwise 443 and 80.",
  addBlockHint:
    "Exact host, *.domain (any depth) or a name like build*.example.com (* inside the first label only), port optional, otherwise 443 and 80. Or an IPv4 address or network such as 203.0.113.0/24: refused after resolution in every mode, even for an allowed host.",
  ipv6: "Flow's proxy dials IPv4 only.",
  invalidPattern:
    "Not a host, *.domain, name like build*.example.com or IPv4 network.",
  // Allowed: the hosts allowed for an hour, above the rules (groupAlways).
  groupHour: "For 1 hour",
  groupAlways: "Always",
  hourNote:
    "Ends by itself. Then the host is gone from every list until the sandbox tries it again.",
  hourUntil: "Until {{time}}",
  minutesLeft: "{{n}} min left",
  allowAlways: "Allow always",
  endNow: "End now",
  // Above a list: rules differing only in a number in their first label.
  mergeLine_one: "{{n}} rule fits",
  mergeLine_other: "{{n}} rules fit",
  merge: "Merge into one",
  address: "Address",
  everyPort: "every port",
  own: "Flow's own address",
  ownFrom: "Flow's own address, from {{name}}",
  actionFailed: "That did not work.",
  recentHost: "Host",
  recentResult: "Result",
  recentFrom: "Asked from",
  recentCount: "7 days",
  recentLast: "Last",
  recentActions: "Actions",
  recentNote:
    "Every host the sandbox reached or tried, per day, kept 30 days; this list shows the last 7.",
  // To decide: its groups, and what happened to each host.
  decideNote:
    "Hosts the sandbox tried that no rule covers yet. Decide once: Allow or Block holds for the whole sandbox.",
  decideResult: "What happened",
  groupWaiting: "Waiting now",
  groupNew: "New since your last visit",
  groupEarlier: "Earlier",
  new: "New",
  emptyUnapproved: "No host without a rule in the last 7 days.",
  unapprovedCapped: "Showing {{shown}} of {{total}}.",
  // One row for the generated names of one domain and port, opened by its toggle.
  groupHosts_one: "{{n}} host",
  groupHosts_other: "{{n}} hosts",
  groupShow: "Show hosts of {{pattern}}",
  groupHide: "Hide hosts of {{pattern}}",
  allowPattern: "Allow {{pattern}}",
  resultBuiltin: "Built-in",
  resultAllowed: "Allowed",
  resultUnlisted: "Let through",
  resultBlocked: "Blocked",
  resultRefused: "Refused",
  resultWaiting: "Waiting",
  fromUnknown: "unknown",
  builtinNote:
    "Built into Flow: what agents, package managers and GitHub need. Always allowed, can't be removed here.",

  // Ask banner, and the waiting questions on the page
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
