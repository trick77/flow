import { useEffect, useId, useRef, type CSSProperties } from "react";
import { createPortal } from "react-dom";
import { useTranslation } from "react-i18next";

import type { TokenUsage, UsageModel, UsageReport } from "../api/types.gen";
import { anyModelLabel, useKnownCatalog } from "../composer/catalog";
import {
  formatCompact,
  formatNumber,
  formatShare,
  formatUsd,
} from "../i18n/format";
import { Icon } from "../shell";
import { UsageChart, type Series } from "./UsageChart";
import {
  buckets,
  cacheShare,
  modelKey,
  share,
  total,
  type Measure,
} from "./report";
import "./usage.css";

const FOCUSABLE =
  'a[href], button:not(:disabled), input:not(:disabled), [tabindex]:not([tabindex="-1"])';

// providerLabel names a provider with the shell's own names.
export function providerLabel(
  provider: string,
  claude: string,
  opencode: string,
): string {
  if (provider === "claude") return claude;
  if (provider === "opencode") return opencode;
  return provider;
}

const KINDS = [
  { key: "input", label: "kindInput", color: "var(--color-tk-in)" },
  { key: "output", label: "kindOutput", color: "var(--color-tk-out)" },
  { key: "cacheRead", label: "kindCacheRead", color: "var(--color-tk-read)" },
  {
    key: "cacheWrite",
    label: "kindCacheWrite",
    color: "var(--color-tk-write)",
  },
] as const;

// TokenKinds is the four-lane bar and its legend, for a usage's tokens.
export function TokenKinds({ usage }: { usage: TokenUsage }) {
  const { t } = useTranslation("usage");
  const lanes = {
    input: usage.inputTokens,
    output: usage.outputTokens,
    cacheRead: usage.cacheReadTokens,
    cacheWrite: usage.cacheWriteTokens,
  };
  const all = total(usage);
  return (
    <>
      <div
        className="up-kinds-bar"
        role="img"
        aria-label={KINDS.map(
          (k) => `${t(k.label)} ${formatCompact(lanes[k.key])}`,
        ).join(", ")}
      >
        {KINDS.map((k) =>
          lanes[k.key] > 0 ? (
            <span
              key={k.key}
              style={{
                flex: `${lanes[k.key]} 1 0`,
                background: k.color,
              }}
            />
          ) : null,
        )}
      </div>
      <div className="up-kinds-legend">
        {KINDS.map((k) => (
          <div className="up-kl" key={k.key}>
            <i style={{ background: k.color }} />
            <span className="n">{t(k.label)}</span>
            <span className="v">{formatCompact(lanes[k.key])}</span>
            <span className="p">{formatShare(share(lanes[k.key], all))}</span>
          </div>
        ))}
      </div>
    </>
  );
}

// modelOf finds the report model behind a key.
function modelOf(report: UsageReport, key: string): UsageModel | undefined {
  return report.models.find((m) => modelKey(m) === key);
}

function modelBuckets(
  report: UsageReport,
  key: string,
  measure: Measure,
): ReturnType<typeof buckets> {
  return buckets(report, measure).map((bucket) => {
    const value = bucket.values.get(key) ?? 0;
    return {
      ...bucket,
      values: new Map([[key, value]]),
      total: value,
    };
  });
}

// UsageModelDialog is one model's detail: its cost, tokens and turns, a chart
// of the window and its token kinds. Escape, the close button and a click
// beside it close it; focus returns to the row that opened it.
export function UsageModelDialog({
  report,
  modelKey: key,
  colors,
  measure = "tokens",
  onClose,
}: {
  report: UsageReport;
  modelKey: string;
  colors: Map<string, string>;
  measure?: Measure;
  onClose: () => void;
}) {
  const { t } = useTranslation("usage");
  const { t: tCommon } = useTranslation("common");
  const catalog = useKnownCatalog();
  const titleId = `${useId()}-title`;
  const dialog = useRef<HTMLDivElement>(null);
  const closeBtn = useRef<HTMLButtonElement>(null);
  const model = modelOf(report, key);
  const byCost = model?.costUsd !== undefined;

  useEffect(() => {
    const before = document.activeElement;
    closeBtn.current?.focus();
    return () => {
      if (before instanceof HTMLElement && before.isConnected) before.focus();
    };
  }, []);

  // A key on the document, not the dialog: a click on plain text moves focus
  // off the dialog in some engines, and Escape must still close it.
  useEffect(() => {
    const onKey = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        onClose();
        return;
      }
      if (e.key !== "Tab") return;
      const els = Array.from(
        dialog.current?.querySelectorAll<HTMLElement>(FOCUSABLE) ?? [],
      );
      e.preventDefault();
      if (els.length === 0) return;
      const at = els.indexOf(document.activeElement as HTMLElement);
      const next = e.shiftKey
        ? (at - 1 + els.length) % els.length
        : (at + 1) % els.length;
      els[next].focus();
    };
    document.addEventListener("keydown", onKey);
    return () => document.removeEventListener("keydown", onKey);
  }, [onClose]);

  if (!model) return null;
  const label =
    model.model === ""
      ? t("unknownModel")
      : (model.label ?? anyModelLabel(catalog, model.model));
  const color = colors.get(key) ?? "var(--color-series-other)";
  const tokens = total(model.usage);
  const effective: Measure = byCost ? measure : "tokens";
  const series: Series[] = [{ key, label, color }];
  const kindUsage = model.usage;

  return createPortal(
    <div
      className="up-dlg-scrim"
      onMouseDown={(e) => {
        if (e.target === e.currentTarget) onClose();
      }}
    >
      <div
        ref={dialog}
        className="up-dlg"
        role="dialog"
        aria-modal="true"
        aria-labelledby={titleId}
        tabIndex={-1}
        onMouseDown={(e) => {
          const target = e.target as HTMLElement;
          if (!target.closest(FOCUSABLE)) {
            e.preventDefault();
            dialog.current?.focus();
          }
        }}
      >
        <div className="up-dlg-in">
          <div className="up-dlg-h">
            <span
              className="up-dot"
              style={{ "--dot": color } as CSSProperties}
            />
            <h2 className="nm" id={titleId}>
              {label}
            </h2>
            <button
              ref={closeBtn}
              type="button"
              className="up-dlg-x"
              aria-label={t("close")}
              onClick={onClose}
            >
              <Icon name="x" />
            </button>
          </div>
          <p className="up-dlg-ds">
            {byCost
              ? t("dialogDescription", {
                  provider: providerLabel(
                    model.provider,
                    tCommon("agentClaude"),
                    tCommon("agentOpencode"),
                  ),
                  share: formatShare(
                    share(model.costUsd ?? 0, report.totals.costUsd ?? 0),
                  ),
                })
              : providerLabel(
                  model.provider,
                  tCommon("agentClaude"),
                  tCommon("agentOpencode"),
                )}
          </p>
          <div className="up-dlg-stats">
            <div>
              <div className="l">{t("statCost")}</div>
              <div className="v">
                {byCost ? formatUsd(model.costUsd ?? 0) : t("none")}
              </div>
            </div>
            <div>
              <div className="l">{t("statTokens")}</div>
              <div className="v">{formatCompact(tokens)}</div>
            </div>
            <div>
              <div className="l">{t("statTurns")}</div>
              <div className="v">{formatNumber(model.turns)}</div>
            </div>
            <div>
              <div className="l">{t("statCache")}</div>
              <div className="v">{formatShare(cacheShare(kindUsage))}</div>
            </div>
          </div>
          <section className="up-dlg-sec">
            <div className="up-sec-h">
              <h3 className="up-h3">
                {effective === "cost"
                  ? t(report.days === 90 ? "weeklyCost" : "dailyCost")
                  : t(report.days === 90 ? "weeklyTokens" : "dailyTokens")}
              </h3>
            </div>
            <UsageChart
              buckets={modelBuckets(report, key, effective)}
              series={series}
              measure={effective}
              titleId={titleId}
              single={key}
              height={200}
            />
          </section>
          <section className="up-dlg-sec">
            <div className="up-sec-h">
              <h3 className="up-h3">{t("tokensByType")}</h3>
              <span className="up-aside">
                {t("cacheShare", { value: formatShare(cacheShare(kindUsage)) })}
              </span>
            </div>
            <TokenKinds usage={kindUsage} />
          </section>
        </div>
      </div>
    </div>,
    document.body,
  );
}
