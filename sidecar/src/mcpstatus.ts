// The session's MCP servers as mcp.status reports them: Claude Code's own
// report (system/init or mcpServerStatus()) normalised against the start spec.

import type { McpServerState, McpServerStatus } from "./contract/events.gen.js";
import type { StartSpec } from "./options.js";

// ReportedServer is one entry of init's mcp_servers or of mcpServerStatus():
// init carries no error and no tools.
export interface ReportedServer {
  name: string;
  status: string;
  error?: string;
  tools?: unknown;
}

// The statuses the SDK names; a newer CLI may send one Flow does not know,
// which reads as unknown rather than failing the contract.
const SDK_STATUSES: ReadonlySet<string> = new Set([
  "connected",
  "failed",
  "needs-auth",
  "pending",
  "disabled",
]);

// mcpStates is the name-sorted list to report. A central server (http in the
// start spec; flow is stdio) the report leaves out reads unknown: the owner
// switched it on and must see that it is not there.
export function mcpStates(
  reported: readonly ReportedServer[],
  servers: StartSpec["mcpServers"],
): McpServerState[] {
  const central = (name: string) =>
    Object.hasOwn(servers ?? {}, name) && servers?.[name]?.type === "http";
  const byName = new Map<string, McpServerState>();
  for (const r of reported) {
    if (typeof r?.name !== "string" || r.name === "" || byName.has(r.name))
      continue;
    // Fixed key order: the lists are compared as JSON.
    const s: McpServerState = {
      name: r.name,
      status: SDK_STATUSES.has(r.status)
        ? (r.status as McpServerStatus)
        : "unknown",
      central: central(r.name),
    };
    if (typeof r.error === "string" && r.error !== "") s.error = r.error;
    if (Array.isArray(r.tools)) s.tools = r.tools.length;
    byName.set(r.name, s);
  }
  for (const name of Object.keys(servers ?? {})) {
    if (central(name) && !byName.has(name))
      byName.set(name, { name, status: "unknown", central: true });
  }
  return [...byName.values()].sort((a, b) =>
    a.name < b.name ? -1 : a.name > b.name ? 1 : 0,
  );
}

// withLastDetails gives init's entries the error and tool count the last
// report had for a server in the same status: init comes with every turn and
// names neither, so without them each turn would flip the list back and forth.
export function withLastDetails(
  states: McpServerState[],
  last: readonly McpServerState[],
): McpServerState[] {
  return states.map((s) => {
    const l = last.find((x) => x.name === s.name);
    if (l === undefined || l.status !== s.status) return s;
    const out: McpServerState = { ...s };
    if (l.error !== undefined) out.error = l.error;
    if (l.tools !== undefined) out.tools = l.tools;
    return out;
  });
}

export function sameStates(
  a: readonly McpServerState[],
  b: readonly McpServerState[],
): boolean {
  return JSON.stringify(a) === JSON.stringify(b);
}
