import { useId } from "react";
import { useTranslation } from "react-i18next";

import type { McpServerState, McpServerStatus } from "../contract/events.gen";
import { formatNumber } from "../i18n/format";
import { useMenu } from "./useMenu";
import "./shell.css";

// Flow's own server is always there: counting it would say nothing about
// the servers the owner added.
const OWN = "flow";

const statusKeys = {
  connected: "mcpStatusConnected",
  failed: "mcpStatusFailed",
  "needs-auth": "mcpStatusNeedsAuth",
  pending: "mcpStatusPending",
  disabled: "mcpStatusDisabled",
  unknown: "mcpStatusUnknown",
} as const satisfies Record<McpServerStatus, string>;

// The dot's tone per status: the sandbox chip's tones (shell.css).
const statusTones: Record<McpServerStatus, string> = {
  connected: "tone-warm",
  failed: "tone-failed",
  "needs-auth": "tone-failed",
  pending: "tone-busy",
  disabled: "",
  unknown: "",
};

const broken = (s: McpServerState) =>
  s.status === "failed" || s.status === "needs-auth";

// McpChip is the session's MCP servers as the agent last reported them
// (mcp.status): "MCP n/m", n of the m servers besides flow connected, red
// when one failed or needs sign-in. Its popover lists each server. No
// report or only flow: no chip.
export function McpChip({ servers }: { servers?: readonly McpServerState[] }) {
  const { t } = useTranslation("shell");
  const { open, setOpen, wrap, menu, button, onKeyDown } = useMenu();
  const popId = useId();
  const shown = (servers ?? [])
    .filter((s) => s.name !== OWN)
    .sort((a, b) => (a.name < b.name ? -1 : a.name > b.name ? 1 : 0));
  if (shown.length === 0) return null;

  const m = shown.length;
  const n = shown.filter((s) => s.status === "connected").length;
  const tone = shown.some(broken) ? "tone-failed" : n === m ? "tone-warm" : "";
  const counts = { n: formatNumber(n), m: formatNumber(m) };

  return (
    <div className="mcp-wrap" ref={wrap} onKeyDown={onKeyDown}>
      <button
        ref={button}
        type="button"
        className={`chip chip-btn mcp-chip ${tone}`}
        aria-haspopup="dialog"
        aria-expanded={open}
        aria-controls={open ? popId : undefined}
        aria-label={t("mcpLabel", counts)}
        title={t("mcpLabel", counts)}
        onClick={() => setOpen((o) => !o)}
      >
        <span className="chip-dot" aria-hidden="true" />
        {/* Not .txt: tight headers drop those words, but "1/3" alone
            would not say what it counts. */}
        <span className="mcp-word">{t("mcpChip")}</span>
        <span className="mono">{t("mcpCount", counts)}</span>
      </button>
      {open && (
        // Not a menu: the rows only report. tabIndex lets a click inside
        // (selecting an error) keep the focus here, so Escape still closes.
        <div
          id={popId}
          className="pop down mcp-pop"
          role="dialog"
          aria-label={t("mcpPop")}
          tabIndex={-1}
          ref={menu}
        >
          <div className="pop-h">{t("mcpPop")}</div>
          <ul className="mcp-list">
            {shown.map((s) => (
              <li key={s.name} className="mcp-row">
                <div className={`mcp-t ${statusTones[s.status]}`}>
                  <span className="chip-dot" aria-hidden="true" />
                  <span className="nm">{s.name}</span>
                  {s.central && (
                    <span className="mcp-central">{t("mcpCentral")}</span>
                  )}
                  <span className="st">{t(statusKeys[s.status])}</span>
                </div>
                {s.tools !== undefined && (
                  <div className="d">
                    {t("mcpTools", {
                      count: s.tools,
                      n: formatNumber(s.tools),
                    })}
                  </div>
                )}
                {s.error && <div className="mcp-err">{s.error}</div>}
              </li>
            ))}
          </ul>
        </div>
      )}
    </div>
  );
}
