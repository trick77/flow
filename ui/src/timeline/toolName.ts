import { useTranslation } from "react-i18next";

// Tool names as the owner reads them. An MCP tool arrives under the name the
// model calls it by: mcp__<server>__<tool> from Claude, <server>_<tool> from
// OpenCode. Flow's own tools get their own verbs; any other MCP tool reads as
// its words and its server. Display only: the tool definitions the model sees
// stay as they are.

// The flow tool server's name, as both providers register it.
const FLOW_SERVER = "flow";

const FLOW_TOOLS = [
  "create_session",
  "send_message",
  "get_status",
  "list_sessions",
  "wait_for_sessions",
  "end_session",
  "list_projects",
  "preview",
  "request_secret",
  "propose_plan",
] as const;

export type FlowTool = (typeof FLOW_TOOLS)[number];

const isFlowTool = (s: string): s is FlowTool =>
  (FLOW_TOOLS as readonly string[]).includes(s);

export type McpName =
  { flow: FlowTool } | { flow?: undefined; server: string; tool: string };

// mcpName parses an MCP tool's name; undefined for any other tool. OpenCode's
// <server>_<tool> cannot be told from a tool's own name, so only Flow's tools
// are recognised in that form.
export function mcpName(name: string): McpName | undefined {
  const m = /^mcp__(.+?)__(.+)$/.exec(name);
  if (m) {
    const [, server, tool] = m;
    if (server === FLOW_SERVER && isFlowTool(tool)) return { flow: tool };
    return { server, tool };
  }
  const prefix = FLOW_SERVER + "_";
  if (name.startsWith(prefix)) {
    const tool = name.slice(prefix.length);
    if (isFlowTool(tool)) return { flow: tool };
  }
  return undefined;
}

// words turns a tool's snake, kebab or camel name into words: create_issue →
// "create issue", getDiagnostics → "get diagnostics".
export function words(s: string): string {
  return s
    .replace(/([a-z0-9])([A-Z])/g, "$1 $2")
    .replace(/[_-]+/g, " ")
    .trim()
    .toLowerCase();
}

// flowToolTarget is what a Flow tool call works on, where its input says it
// in the owner's words: the new session's title, the secret's name.
export function flowToolTarget(
  tool: FlowTool,
  input: unknown,
): string | undefined {
  if (input === null || typeof input !== "object" || Array.isArray(input)) {
    return undefined;
  }
  const field =
    tool === "create_session"
      ? "title"
      : tool === "request_secret"
        ? "name"
        : undefined;
  if (field === undefined) return undefined;
  const v = (input as Record<string, unknown>)[field];
  return typeof v === "string" && v.trim() !== "" ? v.trim() : undefined;
}

// flowToolSessions is the sessions a Flow tool call is about, by id: the one
// it messages, checks or ends, the ones it waits for.
export function flowToolSessions(tool: FlowTool, input: unknown): string[] {
  if (input === null || typeof input !== "object" || Array.isArray(input)) {
    return [];
  }
  const rec = input as Record<string, unknown>;
  const ids =
    tool === "wait_for_sessions"
      ? rec.sessions
      : tool === "send_message" ||
          tool === "get_status" ||
          tool === "end_session"
        ? [rec.session]
        : [];
  if (!Array.isArray(ids)) return [];
  return ids.filter(
    (id): id is string => typeof id === "string" && id.trim() !== "",
  );
}

// useToolName names a tool where only its name is shown (a permission
// request, a background task's latest step, a call that did not work): a
// Flow tool by its own name, another server's by its words and the server;
// any other tool as the provider names it.
export function useToolName(): (name: string) => string {
  const { t } = useTranslation("timeline");
  return (name) => {
    const mcp = mcpName(name);
    if (mcp === undefined) return name;
    if (mcp.flow !== undefined) return t(`flowTools.${mcp.flow}.name`);
    return t("mcpTool", { tool: words(mcp.tool), server: mcp.server });
  };
}
