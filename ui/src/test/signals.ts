import type {
  Signal,
  SignalDelivery,
  SignalDetail,
  SignalFinding,
  SignalProject,
  SignalSettings,
  SignalText,
  SignalToken,
} from "../api/types.gen";

// Hand-made rows for the signals tests.

// finding is one finding of Radar's push.
export const finding = (over: Partial<SignalFinding> = {}): SignalFinding => ({
  repo: "trick77/trakk",
  image: "ghcr.io/trick77/trakk",
  productId: "pr1",
  vulnId: "GO-2026-4123",
  level: "now",
  triggers: ["cvss-high"],
  ecosystem: "Go",
  package: "golang.org/x/net",
  version: "0.30.0",
  fixedIn: "0.31.0",
  running: "0.7.3",
  url: "https://radar.example/vulns/GO-2026-4123",
  ...over,
});

// signal is a signal with its times as the server sets them: started unless
// it never got a session, ended unless its run is still open.
export const signal = (over: Partial<Signal> = {}): Signal => {
  const status = over.status ?? "running";
  const open = status === "pending" || status === "running";
  return {
    id: "sig1",
    repo: "trick77/trakk",
    projectId: "pa",
    projectName: "alpha",
    sessionId: "s1",
    sessionArchived: false,
    status,
    ship: true,
    waiting: false,
    attention: false,
    findings: [finding()],
    progress: {},
    summary: "",
    error: "",
    createdAt: "2026-12-19T13:42:00Z",
    startedAt:
      status === "pending" || status === "unmatched"
        ? undefined
        : "2026-12-19T13:43:00Z",
    finishedAt: open ? undefined : "2026-12-19T14:20:00Z",
    ...over,
  };
};

export const delivery = (
  over: Partial<SignalDelivery> = {},
): SignalDelivery => ({
  id: "dlv1",
  receivedAt: "2026-12-19T13:42:00Z",
  payload: '{"schema":1,"findings":[]}',
  ...over,
});

export const detail = (
  s: Signal,
  deliveries: SignalDelivery[] = [delivery()],
  texts: SignalText[] = [],
): SignalDetail => ({ signal: s, texts, deliveries });

export const signalProject = (
  over: Partial<SignalProject> = {},
): SignalProject => ({
  projectId: "pa",
  projectName: "alpha",
  ship: false,
  ...over,
});

export const settings = (
  over: Partial<SignalSettings> = {},
): SignalSettings => ({
  enabled: true,
  hasToken: true,
  tokenPrefix: "flw_sig_6tQx",
  mcpServerId: "m1",
  model: "claude-opus-5-5",
  lastDeliveryAt: "2026-12-19T14:05:00Z",
  projects: [
    signalProject(),
    signalProject({ projectId: "pb", projectName: "beta", ship: true }),
  ],
  ...over,
});

export const token = (over: Partial<SignalToken> = {}): SignalToken => ({
  token: "flw_sig_6tQx9VbN2mKe4RwH8zLc3PjA7sYd5UfG",
  tokenPrefix: "flw_sig_6tQx",
  ...over,
});
