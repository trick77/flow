import type { TFunction } from "i18next";
import { Fragment, useEffect, useId, useRef, useState } from "react";
import { useTranslation } from "react-i18next";

import type {
  CourseRisk,
  CourseRiskItem,
  CourseRiskKind,
} from "../api/types.gen";
import { formatList, formatNumber, sentence } from "../i18n/format";

type T = TFunction<"course">;

// The kinds that make a merge serious: the change weakened its own checks.
const SERIOUS: readonly CourseRiskKind[] = [
  "floor_lowered",
  "step_removed",
  "check_off",
  "waiver_added",
  "gate_removed",
  "patch_skipped",
];

// The verdict's parts at level look, in the order they are said.
const PARTS = ["checks_changed", "tests_removed", "dependency_added"] as const;

// ship.yaml's top-level keys. checks_changed names a step by its name and a
// setting by its key path: nothing else tells the two apart.
const KEYS = [
  "go",
  "ui",
  "steps",
  "images",
  "postgres",
  "patch",
  "allow",
  "visibility",
  "lint",
  "shell",
  "base",
  "tag_prefix",
  "dependabot",
];
const isSetting = (name: string) =>
  KEYS.includes(name) || (name.includes(".") && !name.includes(" "));

// The kinds the host cuts at a number of items: more on the last one counts
// further items, on any other kind further files.
const CAPPED: readonly CourseRiskKind[] = [
  "checks_changed",
  "dependency_added",
];

// verdict is the change in one sentence.
function verdict(t: T, risk: CourseRisk): string {
  if (risk.level === "serious") return t("risk.serious");
  const parts = PARTS.filter((k) => risk.items.some((i) => i.kind === k));
  return sentence(
    t("risk.look", {
      parts: formatList(parts.map((k) => t(`risk.part.${k}`))),
    }),
  );
}

// what is an item's statement.
function what(t: T, i: CourseRiskItem): string {
  const name = i.name ?? "";
  switch (i.kind) {
    case "floor_lowered":
      return t(name === "patch" ? "risk.patchFloor" : "risk.floor", {
        from: i.from ?? "0",
        to: i.to ?? "0",
      });
    case "step_removed":
      return t("risk.stepRemoved", { name });
    case "check_off":
      if (name === "ui") return t("risk.uiOff");
      return t(name === "ui.lint" ? "risk.lintOff" : "risk.raceOff");
    case "waiver_added":
      return t("risk.waiver", { name });
    case "gate_removed":
      return t("risk.gateRemoved");
    case "patch_skipped":
      return t("risk.patchSkipped");
    case "checks_changed":
      return t(isSetting(name) ? "risk.settingChanged" : "risk.stepChanged", {
        name,
      });
    case "tests_removed":
      return t("risk.testsRemoved", {
        count: i.removed ?? 0,
        removed: formatNumber(i.removed ?? 0),
        added: formatNumber(i.added ?? 0),
      });
    case "dependency_added":
      return t("risk.dependency", { name, to: i.to ?? "" }).trim();
  }
}

// RiskLine is what the change of a waiting merge does to its own checks,
// tests and dependencies, as the host read it from the diff: a verdict and a
// row per finding that opens in place, or one quiet line where nothing is
// delicate. It holds nothing. Nothing was read: nothing shows.
export function RiskLine({ risk }: { risk?: CourseRisk }) {
  const { t } = useTranslation("course");
  const id = useId();
  // The row open, by what it says and its place: two may say the same
  // (a rule waived for two paths).
  const [open, setOpen] = useState<string>();
  if (!risk) return null;
  const files = risk.files ?? 0;
  const size = t("risk.size", {
    files: t("risk.files", { count: files, n: formatNumber(files) }),
    added: formatNumber(risk.added ?? 0),
    removed: formatNumber(risk.removed ?? 0),
  });
  if (risk.level === "none")
    return (
      <p className="rk-quiet">
        {t("risk.none")} <span className="rk-size">{size}</span>
      </p>
    );
  return (
    <>
      <p className="rk-verdict">{verdict(t, risk)}</p>
      <ul className="rk">
        {risk.items.map((item, n) => {
          const key = `${item.kind}:${item.where}:${item.name ?? ""}:${n}`;
          const cut = CAPPED.includes(item.kind) ? (item.more ?? 0) : 0;
          return (
            <Fragment key={key}>
              <Row
                id={`${id}${n}`}
                item={item}
                open={open === key}
                onToggle={() => setOpen(open === key ? undefined : key)}
              />
              {cut > 0 && (
                <li className="rk-total">
                  {t("risk.more", { n: formatNumber(cut) })}
                </li>
              )}
            </Fragment>
          );
        })}
        <li className="rk-total">{size}</li>
      </ul>
      <p className="wl-fine">{t("risk.fine")}</p>
    </>
  );
}

function Row({
  id,
  item,
  open,
  onToggle,
}: {
  id: string;
  item: CourseRiskItem;
  open: boolean;
  onToggle: () => void;
}) {
  const { t } = useTranslation("course");
  // The block ends right above the composer: the last rows open behind it.
  const li = useRef<HTMLLIElement>(null);
  useEffect(() => {
    if (open) li.current?.scrollIntoView?.({ block: "nearest" });
  }, [open]);
  const serious = SERIOUS.includes(item.kind);
  const more = CAPPED.includes(item.kind) ? 0 : (item.more ?? 0);
  const count = (item.files?.length ?? 0) + more;
  const where =
    count > 1 ? t("risk.files", { count, n: formatNumber(count) }) : item.where;
  // The path's last part stays whole, what is before it gives way.
  const cut = where.lastIndexOf("/") + 1;
  return (
    <li ref={li}>
      <button
        type="button"
        className="fold-btn rk-row"
        aria-expanded={open}
        aria-controls={id}
        onClick={onToggle}
      >
        <span
          className={serious ? "rk-dot serious" : "rk-dot"}
          aria-hidden="true"
        />
        <span>
          <span className="sr">
            {t(serious ? "risk.srRed" : "risk.srGold")}
          </span>
          {what(t, item)}
        </span>
        <code className="rk-where">
          {cut > 0 && <span className="rk-dir">{where.slice(0, cut)}</span>}
          <span>{where.slice(cut)}</span>
        </code>
        <span className="chev" aria-hidden="true" />
      </button>
      <div className="rk-more reveal" id={id} hidden={!open}>
        <p>{t(`risk.why.${item.kind}`)}</p>
        <ul>
          {item.kind === "dependency_added" ? (
            <li>{t("risk.dependencyNote")}</li>
          ) : (
            (item.files?.length ? item.files : [item.where]).map((f) => (
              <li key={f}>
                <code>{f}</code>
                {item.kind === "patch_skipped" && item.name && (
                  <span className="rk-note">{item.name}</span>
                )}
              </li>
            ))
          )}
          {more > 0 && <li>{t("risk.more", { n: formatNumber(more) })}</li>}
        </ul>
      </div>
    </li>
  );
}
